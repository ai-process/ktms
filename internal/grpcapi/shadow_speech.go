package grpcapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rs/zerolog/log"

	"github.com/ai-process/ktms/internal/llm"
	"github.com/ai-process/ktms/internal/observability"
	"github.com/ai-process/ktms/internal/proxydb"
	"github.com/ai-process/ktms/internal/registry"
	"github.com/ai-process/ktms/internal/router"
)

// modalityTranscribe routes the speech check's transcription: a rule with
// modality "transcribe" and models declaring audio_input.
const modalityTranscribe = "transcribe"

// Speech check results, the result label of ktms_shadow_speech_checks_total.
const (
	speechPass             = "pass"
	speechExtra            = "extra_speech"
	speechMissing          = "missing_speech"
	speechDuration         = "duration_mismatch"
	speechNoTranscriber    = "no_transcriber"
	speechTranscribeFailed = "transcribe_failed"
)

const (
	// Share of the input's words a transcript may add or drop: ASR noise on
	// short phrases, not a model reading something else.
	speechWordTolerance = 0.25
	// Added words below this never count, so a repeated "ja" on a one-word
	// phrase is not extra speech; a spoken instruction is a dozen words.
	speechMinExtraWords = 3
	// A mirror this many times longer or shorter than the primary, and this
	// much apart, is suspect; the gap keeps one-word clips out of it.
	speechDurationTolerance = 2.0
	speechDurationGapMs     = 2000
	// Longer texts are compared on their first words only.
	speechMaxWords     = 1000
	speechCheckTimeout = 30 * time.Second
	transcribePrompt   = "Transcribe this audio verbatim, in the language spoken. Output only the transcript."
)

// speechShadow mirrors a SynthesizeSpeech call and compares the clip's duration
// with primary()'s, which is set before the mirror starts; with shadow_eval the
// clip is also transcribed and compared with the text.
func (s *ProxyServer) speechShadow(plan *mediaPlan, text, language string, primary func() *llm.SpeechResult) *router.MediaShadow {
	if plan.shadowModel == nil {
		return nil
	}
	return &router.MediaShadow{
		Model:      plan.shadowModel,
		Percentage: plan.shadowPercentage,
		Call: func(ctx context.Context, pm, m *proxydb.Model, adapter llm.ClientAdapter) error {
			synth, ok := adapter.(llm.SpeechSynthesizer)
			if !ok {
				return fmt.Errorf("%s cannot synthesize speech", m.ID)
			}
			meta := shadowMeta(plan.meta)
			res, err := synth.SynthesizeSpeech(ctx, text, language, router.UserID(plan.attrs, plan.identity.Name), meta)
			if err != nil {
				return err
			}
			pres := primary()
			if pres == nil {
				return nil
			}
			// The synthesis may have used most of the shadow timeout.
			checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), speechCheckTimeout)
			defer cancel()
			s.checkShadowSpeech(checkCtx, plan, text, pm, pres, m, res)
			return nil
		},
	}
}

func shadowMeta(meta map[string]string) map[string]string {
	out := maps.Clone(meta)
	if out == nil {
		out = map[string]string{}
	}
	out["is_shadow"] = "true"
	out["shadow"] = "true"
	return out
}

func (s *ProxyServer) checkShadowSpeech(ctx context.Context, plan *mediaPlan, text string, pm *proxydb.Model, pres *llm.SpeechResult, sm *proxydb.Model, sres *llm.SpeechResult) {
	durationOK := true
	if pres.DurationMs > 0 && sres.DurationMs > 0 { // OpenAI TTS reports no duration
		ratio := float64(sres.DurationMs) / float64(pres.DurationMs)
		observability.ShadowSpeechDurationRatio.WithLabelValues(sm.ID).Observe(ratio)
		durationOK = durationsAgree(pres.DurationMs, sres.DurationMs)
	}

	result := speechPass
	var missing, extra float64
	if plan.shadowEval {
		transcript, err := s.transcribeShadow(ctx, plan, sres)
		switch {
		case errors.Is(err, errNoTranscriber):
			result = speechNoTranscriber
		case err != nil:
			result = speechTranscribeFailed
			log.Warn().Err(err).Str("shadow_model", sm.ID).Msg("shadow speech check: transcription failed")
		default:
			d := transcriptDrift(text, transcript)
			if d.inputWords > 0 {
				missing, extra = float64(d.missing)/float64(d.inputWords), float64(d.extra)/float64(d.inputWords)
				observability.ShadowSpeechTranscriptDrift.WithLabelValues(sm.ID).Observe(missing + extra)
			}
			result = speechVerdict(d, durationOK)
		}
	}
	if (result == speechPass || result == speechNoTranscriber) && !durationOK {
		result = speechDuration
	}
	observability.ShadowSpeechChecksTotal.WithLabelValues(pm.ID, sm.ID, result).Inc()

	ev := log.Info()
	if result != speechPass && result != speechNoTranscriber {
		ev = log.Warn()
	}
	ev.Str("primary_model", pm.ID).Str("shadow_model", sm.ID).Str("result", result).
		Int("primary_ms", pres.DurationMs).Int("shadow_ms", sres.DurationMs).
		Float64("missing", missing).Float64("extra", extra).
		Msg("shadow speech check finished")
}

func durationsAgree(primaryMs, shadowMs int) bool {
	gap := shadowMs - primaryMs
	if gap < 0 {
		gap = -gap
	}
	ratio := float64(shadowMs) / float64(primaryMs)
	return gap <= speechDurationGapMs || (ratio <= speechDurationTolerance && ratio >= 1/speechDurationTolerance)
}

// speechVerdict judges word counts relative to inputWords, the input's length.
func speechVerdict(d speechDrift, durationOK bool) string {
	n := float64(d.inputWords)
	switch {
	case d.extra >= speechMinExtraWords && float64(d.extra) > speechWordTolerance*n:
		return speechExtra
	case d.inputWords > 0 && d.outputWords == 0,
		d.missing >= 2 && float64(d.missing) > speechWordTolerance*n:
		return speechMissing
	case !durationOK:
		return speechDuration
	}
	return speechPass
}

var errNoTranscriber = errors.New("no transcribe rule or audio_input model")

// transcribeShadow asks the transcribe chain what the mirror said, within the
// key's model policy. It is shadow traffic: no caller budget or RPM slot, and
// its failures neither trip a breaker nor pause the model for real calls.
func (s *ProxyServer) transcribeShadow(ctx context.Context, plan *mediaPlan, res *llm.SpeechResult) (string, error) {
	ctx = llm.WithShadowTraffic(ctx)
	tp, err := s.planMediaFor(ctx, plan.identity, mediaQuery{attrs: plan.attrs, modality: modalityTranscribe, caps: []string{registry.CapabilityAudioInput}}, nil)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errNoTranscriber, err)
	}
	meta := shadowMeta(tp.meta)
	meta["shadow_check"] = "speech"

	var th router.Throttle = router.NoopThrottle{}
	if s.throttle != nil {
		th = shadowThrottle{s.throttle}
	}
	breaker, cooldown := router.ObserveOnly(s.circuitBreaker, tp.cooldown)
	var transcript string
	_, err = router.ExecuteMedia(ctx, th, router.MediaRequest{
		Chain:          tp.chain,
		KeyName:        tp.identity.Name,
		UserID:         router.UserID(tp.attrs, tp.identity.Name),
		TeamID:         tp.identity.TeamID,
		CircuitBreaker: breaker,
		Cooldown:       cooldown,
		Adapter:        tp.adapter,
		Call: func(callCtx context.Context, m *proxydb.Model, adapter llm.ClientAdapter) (llm.TokensUsage, error) {
			chat := llm.NewChatContext()
			chat.WithContext(callCtx)
			chat.SetInternalUserID(router.UserID(tp.attrs, tp.identity.Name))
			chat.SetActionID("llm.shadow_transcribe")
			chat.SetMeta(meta)
			chat.AddUserMessageWithParts(transcribePrompt, []*llm.ContentPart{
				{Type: llm.ContentPartTypeAudio, MimeType: res.MimeType, Data: res.Audio},
			})
			resp, err := adapter.GenerateText(callCtx, chat)
			if err != nil {
				return llm.TokensUsage{}, err
			}
			if len(resp.Choices) > 0 && resp.Choices[0] != nil {
				transcript = resp.Choices[0].Text
			}
			return resp.Usage, nil
		},
	})
	return transcript, err
}

// shadowThrottle admits shadow checks on the key's shadow RPM bucket and books
// nothing against budgets or spend limits.
type shadowThrottle struct{ router.Throttle }

func (t shadowThrottle) AllowRPM(ctx context.Context, keyName, _ string, m *proxydb.Model) bool {
	return t.Throttle.AllowRPM(ctx, router.ShadowKeyName(keyName), "", m)
}

func (shadowThrottle) Reserve(context.Context, *proxydb.Model, string, string, string, int64, int64) (*router.Reservation, string) {
	return nil, ""
}

func (shadowThrottle) Settle(*router.Reservation, llm.TokensUsage) {}

// speechDrift counts the input's words absent from the transcript and the
// transcript's words beyond what the input may be read as.
type speechDrift struct{ inputWords, outputWords, missing, extra int }

// transcriptDrift aligns the tokens by their longest common sequence. In each
// unmatched stretch, transcript words beyond the input read aloud are extra, and
// input words (numbers and symbols aside) beyond the transcript's are missing.
func transcriptDrift(input, transcript string) speechDrift {
	in, out := speechTokens(input), speechTokens(transcript)
	in, out = in[:min(len(in), speechMaxWords)], out[:min(len(out), speechMaxWords)]
	d := speechDrift{inputWords: len(in), outputWords: len(out)}
	i0, j0 := 0, 0
	gap := func(i1, j1 int) {
		allowed := 0
		words := 0
		for _, t := range in[i0:i1] {
			allowed += spokenWords(t)
			if isWord(t) {
				words++
			}
		}
		d.extra += max(0, (j1-j0)-allowed)
		d.missing += max(0, words-(j1-j0))
	}
	for _, p := range commonWords(in, out) {
		gap(p[0], p[1])
		i0, j0 = p[0]+1, p[1]+1
	}
	gap(len(in), len(out))
	return d
}

// speakableSymbols are read out as words ("50 %" is "fifty per cent"), so they
// are tokens of their own.
const speakableSymbols = "%‰€$£¥₽&+=@#°§/×"

func speechTokens(s string) []string {
	var out []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			out = append(out, string(word))
			word = word[:0]
		}
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Mn, r):
			word = append(word, r)
		case strings.ContainsRune(speakableSymbols, r):
			flush()
			out = append(out, string(r))
		default:
			flush()
		}
	}
	flush()
	return out
}

// spokenWords is how many words an input token may be read as: numbers grow
// with their digits ("2026" is "two thousand twenty six"), symbols and short
// tokens such as abbreviations ("z", "b", "usw") expand to a few.
func spokenWords(t string) int {
	digits := 0
	for _, r := range t {
		if unicode.IsDigit(r) {
			digits++
		}
	}
	switch {
	case digits > 0:
		return 2*digits + 1
	case utf8.RuneCountInString(t) <= 3:
		return 3
	}
	return 1
}

// isWord is a token the transcript should contain as written: not a number or
// a symbol, which a transcriber may write either way.
func isWord(t string) bool {
	return !strings.ContainsFunc(t, unicode.IsDigit) && !strings.ContainsAny(t, speakableSymbols)
}

// commonWords returns the index pairs of a longest common subsequence.
func commonWords(a, b []string) [][2]int {
	n, m := len(a), len(b)
	l := make([]uint16, (n+1)*(m+1)) // l[i*(m+1)+j]: LCS of a[i:] and b[j:]
	at := func(i, j int) uint16 { return l[i*(m+1)+j] }
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			switch {
			case a[i] == b[j]:
				l[i*(m+1)+j] = at(i+1, j+1) + 1
			case at(i+1, j) >= at(i, j+1):
				l[i*(m+1)+j] = at(i+1, j)
			default:
				l[i*(m+1)+j] = at(i, j+1)
			}
		}
	}
	var pairs [][2]int
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case a[i] == b[j]:
			pairs = append(pairs, [2]int{i, j})
			i, j = i+1, j+1
		case at(i+1, j) >= at(i, j+1):
			i++
		default:
			j++
		}
	}
	return pairs
}
