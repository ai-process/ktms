package grpcapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode"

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
	// A mirror this many times longer or shorter than the primary is suspect.
	speechDurationTolerance = 2.0
	speechCheckTimeout      = 30 * time.Second
	transcribePrompt        = "Transcribe this audio verbatim, in the language spoken. Output only the transcript."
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
	ratio := 0.0
	if pres.DurationMs > 0 {
		ratio = float64(sres.DurationMs) / float64(pres.DurationMs)
		observability.ShadowSpeechDurationRatio.WithLabelValues(sm.ID).Observe(ratio)
	}
	durationOK := ratio == 0 || (ratio <= speechDurationTolerance && ratio >= 1/speechDurationTolerance)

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
			missing, extra = transcriptDrift(text, transcript)
			observability.ShadowSpeechTranscriptDrift.WithLabelValues(sm.ID).Observe(missing + extra)
			result = speechVerdict(missing, extra, durationOK)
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

func speechVerdict(missing, extra float64, durationOK bool) string {
	switch {
	case extra > speechWordTolerance:
		return speechExtra
	case missing > speechWordTolerance:
		return speechMissing
	case !durationOK:
		return speechDuration
	}
	return speechPass
}

var errNoTranscriber = errors.New("no transcribe rule or audio_input model")

// transcribeShadow asks the transcribe chain what the mirror said. Like the
// shadow judge it spends no caller budget and is billed as shadow traffic.
func (s *ProxyServer) transcribeShadow(ctx context.Context, plan *mediaPlan, res *llm.SpeechResult) (string, error) {
	ctx = withInternalCall(llm.WithShadowTraffic(ctx))
	tp, err := s.planMediaFor(ctx, plan.identity, mediaQuery{attrs: plan.attrs, modality: modalityTranscribe, caps: []string{registry.CapabilityAudioInput}}, nil)
	if err != nil {
		return "", errNoTranscriber
	}
	meta := shadowMeta(tp.meta)
	meta["shadow_check"] = "speech"

	var th router.Throttle = router.NoopThrottle{}
	if s.throttle != nil {
		th = judgeThrottle{s.throttle}
	}
	var transcript string
	_, err = router.ExecuteMedia(ctx, th, router.MediaRequest{
		Chain:          tp.chain,
		KeyName:        tp.identity.Name,
		UserID:         router.UserID(tp.attrs, tp.identity.Name),
		TeamID:         tp.identity.TeamID,
		Estimate:       int64(res.DurationMs/1000*32 + 100), // about 32 audio tokens a second
		CircuitBreaker: s.circuitBreaker,
		Cooldown:       tp.cooldown,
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

// transcriptDrift is the share of the input's words the transcript lacks and
// the share it adds, by the longest common word sequence.
func transcriptDrift(input, transcript string) (missing, extra float64) {
	in, out := speechWords(input), speechWords(transcript)
	if len(in) == 0 {
		return 0, 0
	}
	common := lcsLen(in, out)
	n := float64(len(in))
	return float64(len(in)-common) / n, float64(len(out)-common) / n
}

func speechWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

func lcsLen(a, b []string) int {
	prev, cur := make([]int, len(b)+1), make([]int, len(b)+1)
	for i := range a {
		for j := range b {
			switch {
			case a[i] == b[j]:
				cur[j+1] = prev[j] + 1
			case prev[j+1] >= cur[j]:
				cur[j+1] = prev[j+1]
			default:
				cur[j+1] = cur[j]
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
