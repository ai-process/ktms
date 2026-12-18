package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ai-process/ktms/internal/llm"
	"github.com/ai-process/ktms/internal/proxydb"
)

type shadowCall struct {
	primary, model string
	shadowTraffic  bool
}

func mediaShadow(pct float64, calls chan<- shadowCall, err error) *MediaShadow {
	return &MediaShadow{
		Model:      &proxydb.Model{ID: "gemini-3.8-flash-tts", Vendor: "google"},
		Percentage: pct,
		Call: func(ctx context.Context, primary, m *proxydb.Model, _ llm.ClientAdapter) error {
			calls <- shadowCall{primary.ID, m.ID, llm.IsShadowTraffic(ctx)}
			return err
		},
	}
}

func okMedia(context.Context, *proxydb.Model, llm.ClientAdapter) (llm.TokensUsage, error) {
	return llm.TokensUsage{Output: 1}, nil
}

// The mirror runs after the primary served, with the model that served it, as
// shadow traffic, and a mirror that fails changes nothing for the caller.
func TestExecuteMediaShadow(t *testing.T) {
	for _, shadowErr := range []error{nil, errors.New("shadow broke")} {
		calls := make(chan shadowCall, 1)
		req := mediaReq(mediaModels("gemini-2.5-flash-preview-tts"), okMedia)
		req.Shadow = mediaShadow(100, calls, shadowErr)

		m, err := ExecuteMedia(context.Background(), noThrottle{}, req)
		if err != nil || m.ID != "gemini-2.5-flash-preview-tts" {
			t.Fatalf("ExecuteMedia = %v, %v", m, err)
		}
		select {
		case c := <-calls:
			if c != (shadowCall{"gemini-2.5-flash-preview-tts", "gemini-3.8-flash-tts", true}) {
				t.Errorf("shadow call %+v", c)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("shadow never ran")
		}
	}
}

func TestExecuteMediaShadowSkipped(t *testing.T) {
	cases := map[string]func(*MediaRequest){
		"zero percent": func(r *MediaRequest) { r.Shadow.Percentage = 0 },
		"primary failed": func(r *MediaRequest) {
			r.Call = func(context.Context, *proxydb.Model, llm.ClientAdapter) (llm.TokensUsage, error) {
				return llm.TokensUsage{}, llm.ErrNoAudioContent
			}
		},
		"shadow is the primary": func(r *MediaRequest) { r.Chain = mediaModels("gemini-3.8-flash-tts") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			calls := make(chan shadowCall, 1)
			req := mediaReq(mediaModels("gemini-2.5-flash-preview-tts"), okMedia)
			req.Shadow = mediaShadow(100, calls, nil)
			mutate(&req)
			_, _ = ExecuteMedia(context.Background(), noThrottle{}, req)
			select {
			case c := <-calls:
				t.Errorf("shadow ran: %+v", c)
			case <-time.After(100 * time.Millisecond):
			}
		})
	}
}
