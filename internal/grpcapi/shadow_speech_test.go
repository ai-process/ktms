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
		input, transcript string
		want              string
	}{
		{phrase, "Hallo, mir geht es sehr gut.", speechPass},
		{phrase, "hallo mir geht's sehr gut", speechPass},
		{"Der Zug fährt um 14:30 Uhr ab.", "Der Zug fährt um vierzehn Uhr dreißig ab.", speechPass},
		{"Der Preis steigt um 50 % im Jahr 2026.", "Der Preis steigt um fünfzig Prozent im Jahr zweitausendsechsundzwanzig.", speechPass},
		{"It costs $1,250.", "It costs one thousand two hundred fifty dollars.", speechPass},
		{"Version 3.8 ist da.", "Version drei Punkt acht ist da.", speechPass},
		{"Wir treffen uns z.B. am Montag.", "Wir treffen uns zum Beispiel am Montag.", speechPass},
		{"Ja.", "Ja, ja.", speechPass},
		{"Snappy", "Snappi", speechPass},
		{"Ćao, kako si?", "Ćao, kako si?", speechPass},
		{"Здраво, како си?", "Здраво како си", speechPass},
		{phrase, spokenInstruction, speechExtra},
		{"Erzähl mir einen Witz.", "Erzähl mir einen Witz. Warum können Geister so schlecht lügen? Weil man durch sie hindurchsieht.", speechExtra},
		{phrase, "", speechMissing},
		{"Hallo! Mir geht es sehr gut, und wie geht es dir heute?", "Hallo! Mir geht", speechMissing},
	}
	for _, c := range cases {
		d := transcriptDrift(c.input, c.transcript)
		if got := speechVerdict(d, true); got != c.want {
			t.Errorf("%q -> %q: %s (%+v), want %s", c.input, c.transcript, got, d, c.want)
		}
	}
	if v := speechVerdict(transcriptDrift(phrase, phrase), false); v != speechDuration {
		t.Errorf("long clip with a clean transcript: %s, want %s", v, speechDuration)
	}
}

func TestDurationsAgree(t *testing.T) {
	cases := []struct {
		primary, shadow int
		want            bool
	}{
		{1500, 1500, true},   // one word, both padded
		{400, 1300, true},    // one word, three times longer but under a second apart
		{2000, 3900, true},   // under the gap
		{10000, 16000, true}, // within the ratio
		{2000, 8000, false},  // 3.8 reading out the instruction
		{10000, 25000, false},
		{9000, 3000, false},
	}
	for _, c := range cases {
		if got := durationsAgree(c.primary, c.shadow); got != c.want {
			t.Errorf("durationsAgree(%d, %d) = %v, want %v", c.primary, c.shadow, got, c.want)
		}
	}
}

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
