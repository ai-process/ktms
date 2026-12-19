package adapters

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/genai"

	"github.com/ai-process/ktms/internal/audio"
	"github.com/ai-process/ktms/internal/llm"
)

func TestTTSTranscriptOnly(t *testing.T) {
	cases := map[string]bool{
		"gemini-2.5-flash-preview-tts": false,
		"gemini-2.5-pro-preview-tts":   false,
		"gemini-3.1-flash-tts-preview": false,
		"gemini-3.8-flash-tts":         true,
		"gemini-3.8-flash-lite-tts":    true,
		"models/gemini-3.8-flash-tts":  true,
		"gemini-3.10-flash-tts":        true,
		"gemini-4-flash-tts":           true,
		"gemini-flash-latest":          false,
		"tts-1":                        false,
		"":                             false,
	}
	for model, want := range cases {
		if got := ttsTranscriptOnly(model); got != want {
			t.Errorf("ttsTranscriptOnly(%q) = %v, want %v", model, got, want)
		}
	}
}

func TestTTSInput(t *testing.T) {
	const phrase = "Hallo! Mir geht es sehr gut."
	if got := ttsInput("gemini-3.8-flash-tts", "German", phrase); got != phrase {
		t.Errorf("3.8 input = %q, want the phrase alone", got)
	}
	got := ttsInput("gemini-2.5-flash-preview-tts", "German", phrase)
	if !strings.HasPrefix(got, "Read the following aloud in German") || !strings.HasSuffix(got, phrase) {
		t.Errorf("2.5 input = %q, want the instruction then the phrase", got)
	}
}

// testWAV is a 16-bit mono WAV at rate holding pcm.
func testWAV(rate uint32, pcm []byte) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+len(pcm)))
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), rate, rate * 2, uint16(2), uint16(16)} {
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(pcm)))
	b.Write(pcm)
	return b.Bytes()
}

func TestSpeechPCM(t *testing.T) {
	samples := []byte{1, 2, 3, 4}
	inline := func(mime string, data []byte) *genai.Part {
		return &genai.Part{InlineData: &genai.Blob{MIMEType: mime, Data: data}}
	}

	pcm, rate, err := speechPCM([]*genai.Part{inline("audio/L16;codec=pcm;rate=16000", samples), {Text: "x"}})
	if err != nil || rate != 16000 || !bytes.Equal(pcm, samples) {
		t.Errorf("raw pcm: got %v, %d, %v", pcm, rate, err)
	}

	pcm, rate, err = speechPCM([]*genai.Part{inline("audio/wav", testWAV(24000, samples))})
	if err != nil || rate != 24000 || !bytes.Equal(pcm, samples) {
		t.Errorf("wav: got %v, %d, %v; the RIFF header must not reach the encoder", pcm, rate, err)
	}

	if _, _, err = speechPCM([]*genai.Part{inline("audio/wav", []byte("RIFF\x00\x00\x00\x00WAVE"))}); err == nil {
		t.Error("broken wav: want an error")
	}
}

// TestSynthesizeSpeechPerModel runs both request shapes against a fake Gemini:
// 2.5 gets the instruction and raw PCM, 3.8 only the phrase and a WAV file.
func TestSynthesizeSpeechPerModel(t *testing.T) {
	if !audio.Available() {
		t.Skip("ffmpeg not on PATH")
	}
	const phrase = "Hallo! Mir geht es sehr gut."
	pcm := make([]byte, 2*24000*2) // two seconds of silence, past MinClipMillis

	for _, tc := range []struct {
		model      string
		wantPrefix bool
		reply      []byte
		mime       string
	}{
		{"gemini-2.5-flash-preview-tts", true, pcm, "audio/L16;codec=pcm;rate=24000"},
		{"gemini-3.8-flash-tts", false, testWAV(24000, pcm), "audio/wav"},
		{"gemini-3.8-flash-lite-tts", false, testWAV(24000, pcm), "audio/wav"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			var sent string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(r.URL.Path, "/v1beta/models/"+tc.model+":generateContent") {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				var req struct {
					Contents []struct {
						Parts []struct {
							Text string `json:"text"`
						} `json:"parts"`
					} `json:"contents"`
				}
				body, _ := io.ReadAll(r.Body)
				if err := json.Unmarshal(body, &req); err != nil {
					t.Errorf("request body: %v", err)
				}
				sent = req.Contents[0].Parts[0].Text
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"`+
					tc.mime+`","data":"`+base64.StdEncoding.EncodeToString(tc.reply)+`"}}]}}]}`)
			}))
			defer srv.Close()

			client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
				APIKey:      "test",
				Backend:     genai.BackendGeminiAPI,
				HTTPOptions: genai.HTTPOptions{BaseURL: srv.URL, APIVersion: "v1beta"},
			})
			if err != nil {
				t.Fatal(err)
			}
			a := NewGoogleAdapter(client, "gemini-2.5-flash", llm.NewThrottleControl(0, 60))
			a.SetTTS(tc.model, "Aoede")

			res, err := a.SynthesizeSpeech(context.Background(), phrase, "German", "u1", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantPrefix != (sent != phrase) || !strings.HasSuffix(sent, phrase) {
				t.Errorf("sent %q", sent)
			}
			if !bytes.HasPrefix(res.Audio, []byte("OggS")) || res.MimeType != "audio/ogg" {
				t.Errorf("audio is not OGG: %q", res.MimeType)
			}
			if res.DurationMs != 2000 || res.Model != tc.model {
				t.Errorf("duration %d ms, model %s; want 2000 ms, %s", res.DurationMs, res.Model, tc.model)
			}
		})
	}
}
