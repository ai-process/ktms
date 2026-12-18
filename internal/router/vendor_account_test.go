package router

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/genai"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ai-process/ktms/internal/llm"
	"github.com/ai-process/ktms/internal/observability"
	"github.com/ai-process/ktms/internal/proxydb"
	"github.com/ai-process/ktms/internal/registry"
)

func vendorStatus(code int) error {
	return genai.APIError{Code: code, Message: "vendor said no"}
}

// A vendor's billing or key failure is not the request's fault: another
// vendor's model in the chain gets the call, and the switch is counted.
func TestExecuteAdvancesOnVendorAccountError(t *testing.T) {
	for _, c := range []struct {
		code   int
		reason string
	}{{402, "billing"}, {401, "auth"}, {403, "auth"}} {
		from, to := "acct-a-"+c.reason, "acct-b-"+c.reason
		broken := &fakeAdapter{responses: []func() (*llm.Response, error){fail(vendorStatus(c.code))}}
		healthy := &fakeAdapter{responses: []func() (*llm.Response, error){ok("hello")}}
		adapters := map[string]llm.ClientAdapter{from: broken, to: healthy}
		metric := observability.FallbacksTotal.WithLabelValues(from, to, c.reason)
		before := testutil.ToFloat64(metric)

		_, m, err := Execute(context.Background(), &recordingThrottle{}, Request{
			Chain:   []*proxydb.Model{model(from, registry.VendorAnthropic, registry.EffortLow), model(to, registry.VendorOpenAI, registry.EffortLow)},
			KeyName: "k", Chat: llm.NewChatContext(),
			Adapter: func(m *proxydb.Model) (llm.ClientAdapter, error) { return adapters[m.ID], nil },
		})
		if err != nil || m.ID != to {
			t.Fatalf("%d: model=%v err=%v, want the next model", c.code, m, err)
		}
		if broken.calls != 1 {
			t.Errorf("%d: failing model called %d times, want 1", c.code, broken.calls)
		}
		if got := testutil.ToFloat64(metric) - before; got != 1 {
			t.Errorf("%d: fallbacks_total{reason=%q} grew by %v, want 1", c.code, c.reason, got)
		}
	}
}

// A model the vendor shut down answers 404 for every request: the next model
// of the chain gets the call, unlike a 404 about the request.
func TestExecuteAdvancesPastShutDownModel(t *testing.T) {
	gone := genai.APIError{Code: 404, Status: "NOT_FOUND", Message: "models/gemini-2.0-flash is not found for API version v1beta"}
	broken := &fakeAdapter{responses: []func() (*llm.Response, error){fail(gone)}}
	healthy := &fakeAdapter{responses: []func() (*llm.Response, error){ok("hello")}}
	adapters := map[string]llm.ClientAdapter{"gemini-2.0-flash": broken, "next": healthy}
	metric := observability.FallbacksTotal.WithLabelValues("gemini-2.0-flash", "next", "model_not_found")
	before := testutil.ToFloat64(metric)

	_, m, err := Execute(context.Background(), &recordingThrottle{}, Request{
		Chain:   []*proxydb.Model{model("gemini-2.0-flash", registry.VendorGoogle, registry.EffortLow), model("next", registry.VendorOpenAI, registry.EffortLow)},
		KeyName: "k", Chat: llm.NewChatContext(),
		Adapter: func(m *proxydb.Model) (llm.ClientAdapter, error) { return adapters[m.ID], nil },
	})
	if err != nil || m.ID != "next" {
		t.Fatalf("model=%v err=%v, want the next model", m, err)
	}
	if broken.calls != 1 {
		t.Errorf("shut-down model called %d times, want 1", broken.calls)
	}
	if got := testutil.ToFloat64(metric) - before; got != 1 {
		t.Errorf("fallbacks_total{reason=model_not_found} grew by %v, want 1", got)
	}
}

var modelGone = genai.APIError{Code: 404, Status: "NOT_FOUND", Message: "models/gemini-2.0-flash is not found for API version v1beta"}

func TestExecuteStreamAdvancesPastShutDownModel(t *testing.T) {
	broken := &fakeStreamAdapter{stream: func(context.Context, *llm.ChatContext, func(llm.StreamChunk) error) error {
		return modelGone
	}}
	healthy := &fakeStreamAdapter{stream: func(_ context.Context, _ *llm.ChatContext, onChunk func(llm.StreamChunk) error) error {
		return onChunk(llm.StreamChunk{Delta: "hi"})
	}}
	adapters := map[string]llm.ClientAdapter{"gpt-4o": broken, "gpt-6-luna": healthy}
	m, err := ExecuteStream(context.Background(), &recordingThrottle{}, Request{
		Chain:   []*proxydb.Model{model("gpt-4o", registry.VendorOpenAI, registry.EffortLow), model("gpt-6-luna", registry.VendorOpenAI, registry.EffortLow)},
		KeyName: "k", Chat: llm.NewChatContext(),
		Adapter: func(m *proxydb.Model) (llm.ClientAdapter, error) { return adapters[m.ID], nil },
	}, func(*proxydb.Model, llm.StreamChunk) error { return nil })
	if err != nil || m.ID != "gpt-6-luna" {
		t.Fatalf("model=%v err=%v, want the next model", m, err)
	}
}

// A chain of shut-down models needs the operator, so the caller gets
// vendor_error, not a status that invites retries.
func TestChainOfShutDownModelsIsVendorError(t *testing.T) {
	gone := func() (*llm.Response, error) { return nil, modelGone }
	adapters := map[string]llm.ClientAdapter{
		"a": &fakeAdapter{responses: []func() (*llm.Response, error){gone}},
		"b": &fakeAdapter{responses: []func() (*llm.Response, error){gone}},
	}
	_, _, err := Execute(context.Background(), &recordingThrottle{}, Request{
		Chain:   []*proxydb.Model{model("a", registry.VendorOpenAI, registry.EffortLow), model("b", registry.VendorOpenAI, registry.EffortLow)},
		KeyName: "k", Chat: llm.NewChatContext(),
		Adapter: func(m *proxydb.Model) (llm.ClientAdapter, error) { return adapters[m.ID], nil },
	})
	st, _ := status.FromError(ToStatus(err))
	if st.Code() != codes.Internal || st.Message() != "vendor_error" {
		t.Fatalf("status = %v %q, want Internal vendor_error", st.Code(), st.Message())
	}
}

// Errors of the request itself fail alike on every model, so they end the chain.
func TestExecuteStopsOnRequestError(t *testing.T) {
	for _, code := range []int{400, 404, 413, 422} {
		first := &fakeAdapter{responses: []func() (*llm.Response, error){fail(vendorStatus(code))}}
		second := &fakeAdapter{responses: []func() (*llm.Response, error){ok("never")}}
		adapters := map[string]llm.ClientAdapter{"a": first, "b": second}
		_, _, err := Execute(context.Background(), &recordingThrottle{}, Request{
			Chain:   []*proxydb.Model{model("a", registry.VendorAnthropic, registry.EffortLow), model("b", registry.VendorOpenAI, registry.EffortLow)},
			KeyName: "k", Chat: llm.NewChatContext(),
			Adapter: func(m *proxydb.Model) (llm.ClientAdapter, error) { return adapters[m.ID], nil },
		})
		if got, _ := llm.ExtractHTTPStatusCode(err); got != code {
			t.Fatalf("%d: err=%v, want the vendor error", code, err)
		}
		if second.calls != 0 || first.calls != 1 {
			t.Errorf("%d: calls first=%d second=%d, want 1 and 0", code, first.calls, second.calls)
		}
	}
}

func TestExecuteStreamAdvancesOnVendorAccountError(t *testing.T) {
	broken := &fakeStreamAdapter{stream: func(context.Context, *llm.ChatContext, func(llm.StreamChunk) error) error {
		return vendorStatus(402)
	}}
	healthy := &fakeStreamAdapter{stream: func(_ context.Context, _ *llm.ChatContext, onChunk func(llm.StreamChunk) error) error {
		return onChunk(llm.StreamChunk{Delta: "hi"})
	}}
	adapters := map[string]llm.ClientAdapter{"a": broken, "b": healthy}
	m, err := ExecuteStream(context.Background(), &recordingThrottle{}, Request{
		Chain:   []*proxydb.Model{model("a", registry.VendorAnthropic, registry.EffortLow), model("b", registry.VendorOpenAI, registry.EffortLow)},
		KeyName: "k", Chat: llm.NewChatContext(),
		Adapter: func(m *proxydb.Model) (llm.ClientAdapter, error) { return adapters[m.ID], nil },
	}, func(*proxydb.Model, llm.StreamChunk) error { return nil })
	if err != nil || m.ID != "b" {
		t.Fatalf("model=%v err=%v, want the next model", m, err)
	}
}

func TestExecuteMediaAdvancesOnVendorAccountError(t *testing.T) {
	metric := observability.FallbacksTotal.WithLabelValues("tts-revoked", "tts-ok", "auth")
	before := testutil.ToFloat64(metric)
	m, err := ExecuteMedia(context.Background(), noThrottle{}, mediaReq(
		mediaModels("tts-revoked", "tts-ok"),
		func(_ context.Context, m *proxydb.Model, _ llm.ClientAdapter) (llm.TokensUsage, error) {
			if m.ID == "tts-revoked" {
				return llm.TokensUsage{}, vendorStatus(401)
			}
			return llm.TokensUsage{Output: 1}, nil
		}))
	if err != nil || m.ID != "tts-ok" {
		t.Fatalf("model=%v err=%v, want the next model", m, err)
	}
	if got := testutil.ToFloat64(metric) - before; got != 1 {
		t.Errorf("fallbacks_total{reason=auth} grew by %v, want 1", got)
	}
}

// A chain that ran out on account errors needs the operator, not a client retry.
func TestToStatusAccountErrorIsVendorError(t *testing.T) {
	st := status.Convert(ToStatus(&ChainExhausted{Last: vendorStatus(402)}))
	if st.Code() != codes.Internal || st.Message() != "vendor_error" {
		t.Errorf("ToStatus = %v %q, want Internal vendor_error", st.Code(), st.Message())
	}
}

// The status must not depend on chain order: a model held back by a throttle
// or a 5xx says more than another model's account failure.
func TestExecuteAccountErrorDoesNotHideOtherFailures(t *testing.T) {
	run := func(th Throttle, errs map[string]error) error {
		adapters := map[string]llm.ClientAdapter{}
		for id, e := range errs {
			adapters[id] = &fakeAdapter{responses: []func() (*llm.Response, error){fail(e)}}
		}
		_, _, err := Execute(context.Background(), th, Request{
			Chain:   []*proxydb.Model{model("a", registry.VendorAnthropic, registry.EffortLow), model("b", registry.VendorOpenAI, registry.EffortLow)},
			KeyName: "k", Chat: llm.NewChatContext(),
			Adapter: func(m *proxydb.Model) (llm.ClientAdapter, error) { return adapters[m.ID], nil },
		})
		return ToStatus(err)
	}
	throttled := &recordingThrottle{rpmDeny: map[string]bool{"b": true}}
	if st := status.Convert(run(throttled, map[string]error{"a": vendorStatus(402)})); st.Code() != codes.ResourceExhausted || st.Message() != "throttled:rpm" {
		t.Errorf("402 then throttled = %v %q, want ResourceExhausted throttled:rpm", st.Code(), st.Message())
	}
	for name, errs := range map[string]map[string]error{
		"401 then 503": {"a": vendorStatus(401), "b": vendorStatus(503)},
		"503 then 401": {"a": vendorStatus(503), "b": vendorStatus(401)},
	} {
		if code := status.Code(run(&recordingThrottle{}, errs)); code != codes.Unavailable {
			t.Errorf("%s = %v, want Unavailable", name, code)
		}
	}
	if st := status.Convert(run(&recordingThrottle{}, map[string]error{"a": vendorStatus(402), "b": vendorStatus(403)})); st.Code() != codes.Internal || st.Message() != "vendor_error" {
		t.Errorf("all account = %v %q, want Internal vendor_error", st.Code(), st.Message())
	}
}
