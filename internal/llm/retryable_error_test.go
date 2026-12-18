package llm

import (
	"errors"
	"fmt"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go/v3"
	"google.golang.org/genai"
)

func TestIsRetryableError_Anthropic_429(t *testing.T) {
	err := &anthropic.Error{StatusCode: 429}
	if !IsRetryableError(err) {
		t.Error("Anthropic 429 should be retryable")
	}
}

func TestIsRetryableError_Anthropic_500(t *testing.T) {
	err := &anthropic.Error{StatusCode: 500}
	if !IsRetryableError(err) {
		t.Error("Anthropic 500 should be retryable")
	}
}

func TestIsRetryableError_Anthropic_503(t *testing.T) {
	err := &anthropic.Error{StatusCode: 503}
	if !IsRetryableError(err) {
		t.Error("Anthropic 503 should be retryable")
	}
}

func TestIsRetryableError_Anthropic_400_NotRetryable(t *testing.T) {
	err := &anthropic.Error{StatusCode: 400}
	if IsRetryableError(err) {
		t.Error("Anthropic 400 should not be retryable")
	}
}

func TestIsRetryableError_OpenAI_429(t *testing.T) {
	err := &openai.Error{StatusCode: 429}
	if !IsRetryableError(err) {
		t.Error("OpenAI 429 should be retryable")
	}
}

func TestIsRetryableError_OpenAI_500(t *testing.T) {
	err := &openai.Error{StatusCode: 500}
	if !IsRetryableError(err) {
		t.Error("OpenAI 500 should be retryable")
	}
}

func TestIsRetryableError_OpenAI_503(t *testing.T) {
	err := &openai.Error{StatusCode: 503}
	if !IsRetryableError(err) {
		t.Error("OpenAI 503 should be retryable")
	}
}

func TestIsRetryableError_OpenAI_400_NotRetryable(t *testing.T) {
	err := &openai.Error{StatusCode: 400}
	if IsRetryableError(err) {
		t.Error("OpenAI 400 should not be retryable")
	}
}

func TestIsRetryableError_Google_429(t *testing.T) {
	err := genai.APIError{Code: 429}
	if !IsRetryableError(err) {
		t.Error("Google 429 should be retryable")
	}
}

func TestIsRetryableError_Google_500(t *testing.T) {
	err := genai.APIError{Code: 500}
	if !IsRetryableError(err) {
		t.Error("Google 500 should be retryable")
	}
}

func TestIsRetryableError_Google_400_NotRetryable(t *testing.T) {
	err := genai.APIError{Code: 400}
	if IsRetryableError(err) {
		t.Error("Google 400 should not be retryable")
	}
}

func TestIsRetryableError_Nil(t *testing.T) {
	if IsRetryableError(nil) {
		t.Error("nil should not be retryable")
	}
}

func TestIsRetryableError_GenericError_NotRetryable(t *testing.T) {
	err := errors.New("generic error")
	if IsRetryableError(err) {
		t.Error("generic error should not be retryable")
	}
}

type mockSmithyAPIError struct {
	code string
}

func (m mockSmithyAPIError) Error() string     { return m.code }
func (m mockSmithyAPIError) ErrorCode() string { return m.code }

type mockHTTPStatusError struct {
	code int
}

func (m mockHTTPStatusError) Error() string       { return fmt.Sprintf("status %d", m.code) }
func (m mockHTTPStatusError) HTTPStatusCode() int { return m.code }

func TestIsRetryableError_Bedrock(t *testing.T) {
	if !IsRetryableError(mockSmithyAPIError{code: "ThrottlingException"}) {
		t.Error("ThrottlingException should be retryable")
	}
	if !IsRetryableError(mockSmithyAPIError{code: "ServiceUnavailableException"}) {
		t.Error("ServiceUnavailableException should be retryable")
	}
	if !IsRetryableError(mockHTTPStatusError{code: 429}) {
		t.Error("HTTP 429 should be retryable")
	}
	if !IsRetryableError(mockHTTPStatusError{code: 503}) {
		t.Error("HTTP 503 should be retryable")
	}
	if IsRetryableError(mockSmithyAPIError{code: "ValidationException"}) {
		t.Error("ValidationException should not be retryable")
	}
	if IsRetryableError(mockHTTPStatusError{code: 400}) {
		t.Error("HTTP 400 should not be retryable")
	}
}

func TestIsContentFilterError(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&openai.Error{Code: "content_filter"}, true},
		{&openai.Error{Code: "ResponsibleAIPolicyViolation"}, true},
		{&openai.Error{Message: "The response was filtered due to the prompt triggering Azure OpenAI's content management policy."}, true},
		{&openai.Error{Code: "invalid_request_error"}, false},
		{mockSmithyAPIError{code: "GuardrailIntervened"}, true},
		{errors.New("bedrock content filter: content_filtered"), true},
		{errors.New("guardrail intervened during generation"), true},
		{errors.New("some error"), false},
		{nil, false},
	}
	for _, c := range cases {
		if got := IsContentFilterError(c.err); got != c.want {
			t.Errorf("IsContentFilterError(%v) = %v, want %v", c.err, got, c.want)
		}
		if got := ShouldSkipToNextModel(c.err); got != c.want {
			t.Errorf("ShouldSkipToNextModel(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestExtractHTTPStatusCode(t *testing.T) {
	cases := []struct {
		err      error
		wantCode int
		wantOk   bool
	}{
		{nil, 0, false},
		{errors.New("plain error"), 0, false},
		{mockHTTPStatusError{code: 429}, 429, true},
		{mockHTTPStatusError{code: 503}, 503, true},
		{&openai.Error{StatusCode: 500}, 500, true},
		{&anthropic.Error{StatusCode: 529}, 529, true},
	}
	for _, c := range cases {
		code, ok := ExtractHTTPStatusCode(c.err)
		if ok != c.wantOk || code != c.wantCode {
			t.Errorf("ExtractHTTPStatusCode(%v) = (%d, %v), want (%d, %v)", c.err, code, ok, c.wantCode, c.wantOk)
		}
	}
}

func TestVendorAccountReason(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"anthropic 402", &anthropic.Error{StatusCode: 402}, "billing"},
		{"openai 402", &openai.Error{StatusCode: 402}, "billing"},
		{"google 402", genai.APIError{Code: 402}, "billing"},
		{"wrapped 402", fmt.Errorf("typesafe: %w", mockHTTPStatusError{code: 402}), "billing"},
		{"anthropic 401", &anthropic.Error{StatusCode: 401}, "auth"},
		{"openai 403", &openai.Error{StatusCode: 403}, "auth"},
		{"google 403", genai.APIError{Code: 403}, "auth"},
		{"bedrock access denied", mockSmithyAPIError{code: "AccessDeniedException"}, "auth"},
		{"bedrock bad credentials", mockSmithyAPIError{code: "UnrecognizedClientException"}, "auth"},
		{"openai insufficient_quota", &openai.Error{StatusCode: 429, Code: "insufficient_quota"}, "billing"},
		{"anthropic low credit", anthropicBody(400, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`), "billing"},
		{"anthropic billing_error", anthropicBody(400, `{"type":"error","error":{"type":"billing_error","message":"payment failed"}}`), "billing"},
		{"anthropic other 400", anthropicBody(400, `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens too large"}}`), ""},
		{"google invalid key", genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Details: []map[string]any{{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "API_KEY_INVALID"}}}, "auth"},
		{"bedrock expired token on 400", bedrockResponseError{status: 400, code: "ExpiredTokenException"}, "auth"},
		{"bedrock validation on 400", bedrockResponseError{status: 400, code: "ValidationException"}, ""},
		{"bad request", &openai.Error{StatusCode: 400}, ""},
		{"bare 404", &anthropic.Error{StatusCode: 404}, ""},
		{"openai model shut down", &openai.Error{StatusCode: 404, Code: "model_not_found"}, "model_not_found"},
		{"openai other 404", &openai.Error{StatusCode: 404, Code: "not_found"}, ""},
		{"openai project without access", &openai.Error{StatusCode: 403, Code: "model_not_found"}, "auth"},
		{"azure deployment gone", &openai.Error{StatusCode: 404, Code: "DeploymentNotFound"}, "model_not_found"},
		{"groq decommissioned", &openai.Error{StatusCode: 400, Code: "model_decommissioned"}, "model_not_found"},
		{"anthropic model shut down", anthropicBody(404, `{"type":"error","error":{"type":"not_found_error","message":"model: claude-sonnet-4-5-20250929"}}`), "model_not_found"},
		{"anthropic file not found", anthropicBody(404, `{"type":"error","error":{"type":"not_found_error","message":"File not found: file_011"}}`), ""},
		{"google model shut down", genai.APIError{Code: 404, Status: "NOT_FOUND", Message: "models/gemini-2.0-flash is not found for API version v1beta, or is not supported for generateContent."}, "model_not_found"},
		{"google file not found", genai.APIError{Code: 404, Status: "NOT_FOUND", Message: "File abc does not exist."}, ""},
		{"too large", mockHTTPStatusError{code: 413}, ""},
		{"unprocessable", genai.APIError{Code: 422}, ""},
		{"rate limit", &openai.Error{StatusCode: 429}, ""},
		{"bedrock validation", mockSmithyAPIError{code: "ValidationException"}, ""},
		{"plain", errors.New("boom"), ""},
		{"nil", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reason, ok := VendorAccountReason(c.err)
			if reason != c.reason || ok != (c.reason != "") {
				t.Errorf("VendorAccountReason = %q, %v; want %q", reason, ok, c.reason)
			}
			if got := ShouldSkipToNextModel(c.err); got != (c.reason != "") {
				t.Errorf("ShouldSkipToNextModel = %v, want %v", got, c.reason != "")
			}
		})
	}
}

// anthropicBody builds an Anthropic API error the way the SDK decodes one.
func anthropicBody(status int, body string) error {
	e := &anthropic.Error{StatusCode: status}
	if err := e.UnmarshalJSON([]byte(body)); err != nil {
		panic(err)
	}
	return e
}

// bedrockResponseError mirrors the AWS SDK: the API error code rides inside a
// response error that also carries the HTTP status.
type bedrockResponseError struct {
	status int
	code   string
}

func (e bedrockResponseError) Error() string       { return e.code }
func (e bedrockResponseError) HTTPStatusCode() int { return e.status }
func (e bedrockResponseError) Unwrap() error       { return mockSmithyAPIError{code: e.code} }
