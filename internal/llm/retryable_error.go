package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go/v3"
	"google.golang.org/genai"
)

// ErrNoAudioContent marks a TTS reply that arrived intact but carried no audio —
// the preview models answer 200 with text instead. Retryable on purpose: it is
// transient per call, and treating it as terminal stops the chain from ever
// reaching another vendor.
var ErrNoAudioContent = errors.New("no audio in TTS response")

// HTTPStatusError is any vendor error carrying a raw HTTP status — the hand
// -rolled adapters implement it so retryability stays in one place.
type HTTPStatusError interface {
	error
	HTTPStatus() int
}

// ExtractHTTPStatusCode resolves HTTP status codes across supported provider SDKs.
func ExtractHTTPStatusCode(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	var httpErr HTTPStatusError
	if errors.As(err, &httpErr) {
		return httpErr.HTTPStatus(), true
	}
	var openaiErr *openai.Error
	if errors.As(err, &openaiErr) && openaiErr != nil {
		return openaiErr.StatusCode, true
	}
	var anthropicErr *anthropic.Error
	if errors.As(err, &anthropicErr) && anthropicErr != nil {
		return anthropicErr.StatusCode, true
	}
	var genaiErr genai.APIError
	if errors.As(err, &genaiErr) {
		return genaiErr.Code, true
	}
	type httpStatusCodeError interface {
		HTTPStatusCode() int
	}
	var httpStatusErr httpStatusCodeError
	if errors.As(err, &httpStatusErr) {
		return httpStatusErr.HTTPStatusCode(), true
	}
	return 0, false
}

// IsRetryableError returns true if the error is from an LLM API and has a retryable
// HTTP status code (429 Too Many Requests or 5xx server errors), or is a transport
// failure (reset, refused, EOF on a reused connection) that never got a status.
func IsRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNoAudioContent) || errors.Is(err, ErrJudgmentUnsupported) || errors.Is(err, ErrEmbeddingUnsupported) ||
		errors.Is(err, ErrTranslationUnsupported) || errors.Is(err, ErrUnsupportedLanguagePair) {
		return true
	}
	if code, ok := ExtractHTTPStatusCode(err); ok {
		return code == 429 || (code >= 500 && code < 600)
	}
	type smithyAPIError interface {
		ErrorCode() string
	}
	var smithyErr smithyAPIError
	if errors.As(err, &smithyErr) {
		switch smithyErr.ErrorCode() {
		case "ThrottlingException", "ServiceUnavailableException", "InternalServerException", "ModelTimeoutException", "ModelErrorException":
			return true
		}
	}
	return IsTransportFailure(err)
}

// IsTransportFailure covers what vendor SDKs used to retry on their own: the
// connection failed before a status arrived. Caller cancellations, DNS misses
// and TLS verification failures are excluded: retrying them cannot help.
func IsTransportFailure(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.IsTimeout || dnsErr.IsTemporary
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(safeErrorString(err))
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "tls handshake timeout") ||
		strings.Contains(msg, "i/o timeout") ||
		strings.Contains(msg, "broken pipe")
}

// safeErrorString guards against SDK errors whose Error() dereferences a
// request that hand-built errors leave nil.
func safeErrorString(err error) (s string) {
	defer func() {
		if r := recover(); r != nil {
			s = ""
		}
	}()
	return err.Error()
}

// SkipToNextModel is implemented by errors that should bypass model-level retries
// and immediately advance to the next model in the fallback chain (e.g. pool capacity exhausted).
type SkipToNextModel interface {
	error
	SkipToNextModel() bool
}

// IsContentFilterError reports whether err indicates an Azure or vendor content filter block.
func IsContentFilterError(err error) bool {
	if err == nil {
		return false
	}
	var openaiErr *openai.Error
	if errors.As(err, &openaiErr) && openaiErr != nil {
		code := strings.ToLower(openaiErr.Code)
		if code == "content_filter" || code == "responsibleaipolicyviolation" {
			return true
		}
		msg := strings.ToLower(openaiErr.Message)
		return strings.Contains(msg, "content filter") || strings.Contains(msg, "content management policy")
	}
	type smithyAPIError interface {
		ErrorCode() string
	}
	var smithyErr smithyAPIError
	if errors.As(err, &smithyErr) {
		code := strings.ToLower(smithyErr.ErrorCode())
		if strings.Contains(code, "guardrail") || strings.Contains(code, "contentfilter") {
			return true
		}
	}
	msg := strings.ToLower(safeErrorString(err))
	if strings.Contains(msg, "content filter") || strings.Contains(msg, "guardrail intervened") {
		return true
	}
	return false
}

// ShouldSkipToNextModel reports whether err or any wrapped error indicates that
// the chain should advance to the next candidate model immediately.
func ShouldSkipToNextModel(err error) bool {
	if err == nil {
		return false
	}
	var s SkipToNextModel
	if errors.As(err, &s) {
		return s.SkipToNextModel()
	}
	if _, ok := VendorAccountReason(err); ok {
		return true
	}
	return IsContentFilterError(err)
}

// VendorAccountReason classifies failures of the vendor account rather than of
// the request: "billing" for 402 (credits, payment), "auth" for 401/403 (key
// revoked or without rights), "model_not_found" for a model the vendor shut down
// or never had. Another model of the chain can still answer these.
func VendorAccountReason(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	if modelNotFound(err) {
		return "model_not_found", true
	}
	if reason, ok := accountReasonByBody(err); ok {
		return reason, true
	}
	if code, ok := ExtractHTTPStatusCode(err); ok {
		switch code {
		case 402:
			return "billing", true
		case 401, 403:
			return "auth", true
		}
	}
	return "", false
}

// accountReasonByBody catches account failures that vendors send under other
// statuses: OpenAI's 429 insufficient_quota, Gemini's 400 API_KEY_INVALID,
// Anthropic's low credit balance on 400, and Bedrock's credential errors.
func accountReasonByBody(err error) (string, bool) {
	type smithyAPIError interface {
		ErrorCode() string
	}
	var smithyErr smithyAPIError
	if errors.As(err, &smithyErr) {
		switch smithyErr.ErrorCode() {
		case "AccessDeniedException", "UnrecognizedClientException", "ExpiredTokenException":
			return "auth", true
		}
	}
	var openaiErr *openai.Error
	if errors.As(err, &openaiErr) && openaiErr != nil && openaiErr.Code == "insufficient_quota" {
		return "billing", true
	}
	var anthropicErr *anthropic.Error
	if errors.As(err, &anthropicErr) && anthropicErr != nil {
		if anthropicErr.Type() == "billing_error" ||
			strings.Contains(strings.ToLower(anthropicErr.RawJSON()), "credit balance is too low") {
			return "billing", true
		}
	}
	var genaiErr genai.APIError
	if errors.As(err, &genaiErr) {
		for _, d := range genaiErr.Details {
			if d["reason"] == "API_KEY_INVALID" {
				return "auth", true
			}
		}
	}
	return "", false
}

// modelNotFound reports that the vendor does not serve the requested model, as
// after a shutdown. A bare 404 is not enough: it can name a file or a batch.
// OpenAI's 403 model_not_found is a project without access: that stays auth.
func modelNotFound(err error) bool {
	var openaiErr *openai.Error
	if errors.As(err, &openaiErr) && openaiErr != nil {
		switch openaiErr.Code {
		case "model_not_found", "DeploymentNotFound": // OpenAI; Azure
			return openaiErr.StatusCode == 404
		case "model_decommissioned": // Groq, on 400
			return true
		}
		return false
	}
	var anthropicErr *anthropic.Error
	if errors.As(err, &anthropicErr) && anthropicErr != nil {
		if anthropicErr.StatusCode != 404 || anthropicErr.Type() != "not_found_error" {
			return false
		}
		var body struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		return json.Unmarshal([]byte(anthropicErr.RawJSON()), &body) == nil &&
			strings.HasPrefix(body.Error.Message, "model:")
	}
	var genaiErr genai.APIError
	if errors.As(err, &genaiErr) {
		return genaiErr.Code == 404 && genaiErr.Status == "NOT_FOUND" &&
			strings.HasPrefix(genaiErr.Message, "models/")
	}
	return false
}

// CapacityExhausted marks errors caused by local queue or pool saturation.
// These bypass circuit breaker failure accounting and skip to fallback models.
type CapacityExhausted interface {
	CapacityExhausted() bool
}

// IsCapacityExhausted reports whether err signals local capacity or queue saturation.
func IsCapacityExhausted(err error) bool {
	if err == nil {
		return false
	}
	var capErr CapacityExhausted
	if errors.As(err, &capErr) {
		return capErr.CapacityExhausted()
	}
	return false
}
