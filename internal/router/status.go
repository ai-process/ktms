package router

import (
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/ai-process/ktms/internal/audio"
	"github.com/ai-process/ktms/internal/circuitbreaker"
	"github.com/ai-process/ktms/internal/llm"
	"github.com/ai-process/ktms/internal/spendlimit"
)

// InsufficientQuota is the OpenAI-compatible code for an exhausted spend limit.
const InsufficientQuota = "insufficient_quota"

// Sentinels for the documented error contract (see proto/ktms/v1/gateway.proto).
var (
	ErrNotConfigured     = errors.New("not_configured")
	ErrNoCapableModel    = errors.New("no_capable_model")
	ErrNoVendorKey       = errors.New("no_vendor_key")
	ErrModelAccessDenied = errors.New("model_access_denied")
)

// ChainExhausted reports a chain walked to the end without a response.
type ChainExhausted struct {
	Last             error  // last vendor error, nil when every model was skipped
	AllThrottled     bool   // every model skipped by a throttle
	ThrottleKind     string // "rpm" | "budget_key" | "budget_user" | spendlimit reasons
	AllCircuitBroken bool   // every model skipped because circuit breaker is open
	AnyCircuitBroken bool   // observed at least one open circuit in chain; retained for telemetry and tests
	// RetryAfter is when the first model frees up if every one was paused, else zero.
	RetryAfter time.Duration
}

func (e *ChainExhausted) Error() string {
	if e.AllCircuitBroken {
		return "chain exhausted: circuit_broken: all upstream models temporarily unavailable"
	}
	if e.AllThrottled {
		return "chain exhausted: throttled:" + e.ThrottleKind
	}
	return fmt.Sprintf("chain exhausted: %v", e.Last)
}

func (e *ChainExhausted) Unwrap() error { return e.Last }

// ToStatus maps router errors onto the gRPC contract. Clients retry only on
// Unavailable; everything else is theirs to handle.
func ToStatus(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, ErrNotConfigured):
		return status.Error(codes.FailedPrecondition, "not_configured")
	case errors.Is(err, llm.ErrInvalidMedia), errors.Is(err, llm.ErrJudgeTooLarge):
		return status.Error(codes.InvalidArgument, "bad_request: "+err.Error())
	case errors.Is(err, llm.ErrContentBlocked):
		return status.Error(codes.FailedPrecondition, "content_blocked")
	case errors.Is(err, ErrModelAccessDenied):
		return status.Error(codes.PermissionDenied, "model access denied by key or team policy")
	case errors.Is(err, ErrNoCapableModel), errors.Is(err, llm.ErrJudgmentUnsupported), errors.Is(err, llm.ErrEmbeddingUnsupported),
		errors.Is(err, llm.ErrTranslationUnsupported):
		return status.Error(codes.FailedPrecondition, "no_capable_model")
	case errors.Is(err, llm.ErrUnsupportedLanguagePair):
		return status.Error(codes.FailedPrecondition, "unsupported_language_pair")
	case errors.Is(err, ErrNoVendorKey):
		return status.Error(codes.FailedPrecondition, "no_vendor_key")
	case errors.Is(err, llm.ErrOutputTruncated):
		return status.Error(codes.FailedPrecondition, "output_truncated")
	case errors.Is(err, audio.ErrFFmpegMissing):
		return status.Error(codes.Unimplemented, "ffmpeg_missing: ffmpeg is required for Gemini speech synthesis: install ffmpeg or use the 'coyl/ktms:audio' container image")
	// Streaming mid-stream stalls cannot fall back once chunks have emitted,
	// returning directly to the caller as Unavailable rather than ChainExhausted.
	case errors.Is(err, circuitbreaker.ErrUpstreamTimeout):
		return status.Error(codes.Unavailable, "vendors_unavailable")
	}
	var exhausted *ChainExhausted
	if errors.As(err, &exhausted) {
		if exhausted.AllCircuitBroken {
			return status.Error(codes.Unavailable, "vendors_unavailable")
		}
		if exhausted.AllThrottled {
			return throttledStatus(exhausted.ThrottleKind, time.Now())
		}
		// A chain that ended on the vendor's billing or keys needs the operator,
		// not a client retry, so it stays vendor_error.
		if _, account := llm.VendorAccountReason(exhausted.Last); !account &&
			(llm.IsRetryableError(exhausted.Last) || llm.ShouldSkipToNextModel(exhausted.Last)) {
			return unavailableStatus(exhausted)
		}
		return status.Error(codes.Internal, "vendor_error")
	}
	return status.Error(codes.Internal, "vendor_error")
}

// unavailableStatus passes on when the first paused model frees up, so
// clients wait instead of hammering a chain that is entirely paused.
func unavailableStatus(exhausted *ChainExhausted) error {
	st := status.New(codes.Unavailable, "vendors_unavailable")
	if exhausted.RetryAfter <= 0 {
		return st.Err()
	}
	withInfo, err := st.WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(exhausted.RetryAfter)})
	if err != nil {
		log.Error().Err(err).Msg("attach retry info to vendor cooldown")
		return st.Err()
	}
	return withInfo.Err()
}

// throttledStatus carries a RetryInfo until the period resets for spend
// refusals, so gRPC clients and the HTTP layer can tell when to come back.
func throttledStatus(kind string, now time.Time) error {
	if kind == spendlimit.ReasonUnavailable {
		return status.Error(codes.Unavailable, "throttled:"+kind)
	}
	st := status.New(codes.ResourceExhausted, "throttled:"+kind)
	retry, ok := spendlimit.RetryAfter(kind, now)
	if !ok {
		return st.Err()
	}
	withInfo, err := st.WithDetails(
		&errdetails.ErrorInfo{Reason: InsufficientQuota, Domain: "ktms"},
		&errdetails.RetryInfo{RetryDelay: durationpb.New(retry)},
	)
	if err != nil {
		log.Error().Err(err).Str("kind", kind).Msg("attach retry info to spend refusal")
		return st.Err()
	}
	return withInfo.Err()
}
