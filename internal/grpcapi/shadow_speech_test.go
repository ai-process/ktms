package grpcapi

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	pb "github.com/ai-process/ktms/gen/ktms/v1"
	"github.com/ai-process/ktms/internal/llm"
	"github.com/ai-process/ktms/internal/observability"
	"github.com/ai-process/ktms/internal/proxydb"
	"github.com/ai-process/ktms/internal/registry"
)

const phrase = "Hallo! Mir geht es sehr gut."

// What gemini-3.8-flash-tts said when given the instruction meant for 2.5.
const spokenInstruction = "Read the following aloud in German, exactly as written, with native German pronunciation. Do not translate it: Hallo! Mir geht es sehr gut."

func TestTranscriptDrift(t *testing.T) {
	cases := []struct {
		transcript     string
		missing, extra float64
		verdict        string
	}{
		{"Hallo, mir geht es sehr gut.", 0, 0, speechPass},
		{"hallo mir geht's sehr gut", 1.0 / 6, 1.0 / 6, speechPass},
		{"Hallo, mir geht", 0.5, 0, speechMissing},
		{spokenInstruction, 0, 17.0 / 6, speechExtra},
		{"", 1, 0, speechMissing},
	}
	for _, c := range cases {
		missing, extra := transcriptDrift(phrase, c.transcript)
		if !near(missing, c.missing) || !near(extra, c.extra) {
			t.Errorf("%q: missing %.3f extra %.3f, want %.3f %.3f", c.transcript, missing, extra, c.missing, c.extra)
		}
		if v := speechVerdict(missing, extra, true); v != c.verdict {
			t.Errorf("%q: verdict %s, want %s", c.transcript, v, c.verdict)
		}
	}
	if v := speechVerdict(0, 0, false); v != speechDuration {
		t.Errorf("long clip with a clean transcript: %s, want %s", v, speechDuration)
	}
}

func near(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

// speaker is a TTS model that reports what it was asked for.
type speaker struct {
	durationMs int
	mu         sync.Mutex
	meta       map[string]string
}

func (s *speaker) GenerateText(context.Context, *llm.ChatContext) (*llm.Response, error) {
	return nil, nil
}

func (s *speaker) SynthesizeSpeech(_ context.Context, _, _, _ string, meta map[string]string) (*llm.SpeechResult, error) {
	s.mu.Lock()
	s.meta = meta
	s.mu.Unlock()
	return &llm.SpeechResult{Audio: []byte("OggS"), MimeType: "audio/ogg", DurationMs: s.durationMs}, nil
}

// transcriber answers every audio clip with the same text.
type transcriber struct{ text string }

func (t transcriber) GenerateText(_ context.Context, chat *llm.ChatContext) (*llm.Response, error) {
	if chat.GetMeta()["shadow"] != "true" {
		return nil, context.Canceled // only shadow checks transcribe here
	}
	return &llm.Response{Choices: []*llm.Message{{Text: t.text}}}, nil
}

// A rule mirroring 2.5 TTS to 3.8 flags the 3.8 bug: the transcript carries
// the instruction and the clip is four times as long.
func TestSynthesizeSpeechShadowCheck(t *testing.T) {
	cases := []struct {
		name, primary, shadow string
		eval                  bool
		shadowMs              int
		transcript            string
		want                  string
	}{
		{"spoken instruction", "p1", "s1", true, 8000, spokenInstruction, speechExtra},
		{"clean", "p2", "s2", true, 2100, "Hallo, mir geht es sehr gut.", speechPass},
		{"no eval, long clip", "p3", "s3", false, 8000, "", speechDuration},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tts := func(id string) *proxydb.Model {
				return &proxydb.Model{ID: id, Vendor: registry.VendorGoogle, Efforts: []string{registry.EffortLow},
					Capabilities: []string{registry.CapabilityTTS}, Enabled: true}
			}
			stt := &proxydb.Model{ID: "stt-" + c.name, Vendor: registry.VendorGoogle, Efforts: []string{registry.EffortLow},
				Capabilities: []string{registry.CapabilityAudioInput}, Enabled: true}
			rules := []*proxydb.Rule{
				{Name: "tts", Effort: registry.EffortLow, Attributes: map[string]string{"modality": "tts"}, Enabled: true,
					Use: []string{c.primary}, ShadowModel: c.shadow, ShadowPercentage: 100, ShadowEval: c.eval},
				{Name: "stt", Effort: registry.EffortLow, Attributes: map[string]string{"modality": "transcribe"}, Enabled: true,
					Use: []string{stt.ID}},
			}
			snap := registry.NewSnapshotForTest([]*proxydb.Model{tts(c.primary), tts(c.shadow), stt}, rules,
				map[string]map[string]string{"key1": {registry.VendorGoogle: "secret"}}, nil)
			shadow := &speaker{durationMs: c.shadowMs}
			snap.SetAdapter("key1", c.primary, &speaker{durationMs: 2000})
			snap.SetAdapter("key1", c.shadow, shadow)
			snap.SetAdapter("key1", stt.ID, transcriber{c.transcript})

			s := NewProxyServer(fixedSnapshot{snap}, nil)
			resp, err := s.SynthesizeSpeech(testIdentity(), &pb.SynthesizeSpeechRequest{Text: phrase, Language: "German"})
			if err != nil || resp.GetResolvedModel() != c.primary {
				t.Fatalf("SynthesizeSpeech = %v, %v", resp, err)
			}

			counter := observability.ShadowSpeechChecksTotal.WithLabelValues(c.primary, c.shadow, c.want)
			deadline := time.Now().Add(3 * time.Second)
			for testutil.ToFloat64(counter) != 1 {
				if time.Now().After(deadline) {
					t.Fatalf("no %s check recorded", c.want)
				}
				time.Sleep(10 * time.Millisecond)
			}
			shadow.mu.Lock()
			defer shadow.mu.Unlock()
			if shadow.meta["shadow"] != "true" || shadow.meta["is_shadow"] != "true" {
				t.Errorf("shadow call meta %v, want it marked as shadow", shadow.meta)
			}
		})
	}
}
