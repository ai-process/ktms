package router

import (
	"context"
	"errors"
	"sync"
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

// rpmRecorder records whose RPM bucket each call takes.
type rpmRecorder struct {
	NoopThrottle
	mu    sync.Mutex
	takes []string
}

func (r *rpmRecorder) AllowRPM(_ context.Context, keyName, userID string, m *proxydb.Model) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.takes = append(r.takes, keyName+"|"+userID+"|"+m.ID)
	return true
}

// A slow or panicking mirror neither delays nor breaks the caller's answer, and
// takes its RPM slot from the key's shadow bucket, not the caller's.
func TestExecuteMediaShadowIsolated(t *testing.T) {
	release := make(chan struct{})
	ran := make(chan struct{}, 2)
	for _, behaviour := range []string{"blocks", "panics"} {
		th := &rpmRecorder{}
		req := mediaReq(mediaModels("gemini-2.5-flash-preview-tts"), okMedia)
		req.UserID = "user-1"
		req.Shadow = &MediaShadow{
			Model:      &proxydb.Model{ID: "gemini-3.8-flash-tts", Vendor: "google"},
			Percentage: 100,
			Call: func(context.Context, *proxydb.Model, *proxydb.Model, llm.ClientAdapter) error {
				ran <- struct{}{}
				if behaviour == "panics" {
					panic("shadow blew up")
				}
				<-release
				return nil
			},
		}
		start := time.Now()
		if _, err := ExecuteMedia(context.Background(), th, req); err != nil {
			t.Fatalf("%s: ExecuteMedia: %v", behaviour, err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s: the caller waited %v for the mirror", behaviour, d)
		}
		select {
		case <-ran:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: shadow never ran", behaviour)
		}
		th.mu.Lock()
		want := []string{"generation|user-1|gemini-2.5-flash-preview-tts", "shadow:generation||gemini-3.8-flash-tts"}
		if len(th.takes) != 2 || th.takes[0] != want[0] || th.takes[1] != want[1] {
			t.Errorf("%s: RPM taken %v, want %v", behaviour, th.takes, want)
		}
		th.mu.Unlock()
	}
	close(release)
}

type recordingBreaker struct{ reports, releases int }

func (b *recordingBreaker) Allow(string, string) bool                     { return true }
func (b *recordingBreaker) Report(context.Context, string, string, error) { b.reports++ }
func (b *recordingBreaker) Release(string, string)                        { b.releases++ }
func (b *recordingBreaker) IsClosed(string, string) bool                  { return false }

type recordingCooldown struct{ pauses int }

func (c *recordingCooldown) Remaining(*proxydb.Model) time.Duration { return 0 }
func (c *recordingCooldown) Pause(*proxydb.Model, time.Duration) time.Duration {
	c.pauses++
	return time.Minute
}

// A shadow check's failures stay its own: an open breaker is honoured, but
// nothing is reported to it and a 429 pauses no model for real calls.
func TestObserveOnly(t *testing.T) {
	cb, cd := &recordingBreaker{}, &recordingCooldown{}
	b, c := ObserveOnly(cb, cd)
	if b.Allow("google", "m") {
		t.Error("an open breaker must still skip the model")
	}
	b.Report(context.Background(), "google", "m", errors.New("boom"))
	b.Release("google", "m")
	if c.Pause(&proxydb.Model{ID: "m"}, time.Minute) != 0 || cb.reports+cb.releases+cd.pauses != 0 {
		t.Errorf("reports %d, releases %d, pauses %d; want none", cb.reports, cb.releases, cd.pauses)
	}
	if b, c := ObserveOnly(nil, nil); b != nil || c != nil {
		t.Error("nil stays nil, so the chain walk skips the checks")
	}
}
