package grpcapi

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/ai-process/ktms/gen/ktms/v1"
	"github.com/ai-process/ktms/internal/apikeys"
	"github.com/ai-process/ktms/internal/guardrails"
	"github.com/ai-process/ktms/internal/llm"
	"github.com/ai-process/ktms/internal/proxydb"
	"github.com/ai-process/ktms/internal/registry"
	"github.com/ai-process/ktms/internal/router"
)

// ModalityAttribute is set by the proxy on speech and image calls so a rule can
// pin them without the caller naming a model. Reserved: a caller's own value is
// overwritten.
const ModalityAttribute = "modality"

const (
	modalityTTS   = "tts"
	modalityImage = "image"
)

// mediaEffort is the tier speech and image route at. They have no effort of
// their own — the capability filter decides what can serve them — but rules are
// keyed by effort, so they need one, and the cheapest is the honest default.
const mediaEffort = registry.EffortLow

func (s *ProxyServer) SynthesizeSpeech(ctx context.Context, req *pb.SynthesizeSpeechRequest) (*pb.SynthesizeSpeechResponse, error) {
	if req.GetText() == "" {
		return nil, status.Error(codes.InvalidArgument, "bad_request: text is empty")
	}
	speechText := req.GetText()
	if s.guardrails != nil && s.guardrails.Enabled {
		var vault *guardrails.TokenVault
		if s.guardrails.PIIAction == guardrails.ActionRedact {
			vault = guardrails.NewTokenVault()
		}
		redacted, _, err := s.guardrails.InspectText(ctx, speechText, vault)
		if err != nil {
			return nil, guardrailStatus(err)
		}
		speechText = redacted
	}
	plan, err := s.planMedia(ctx, req.GetAttributes(), req.GetModelOverride(), modalityTTS, registry.CapabilityTTS)
	if err != nil {
		return nil, err
	}

	estimate := int64(len([]rune(speechText))/4 + 1)
	settleKey, err := s.admitKey(ctx, plan.identity, estimate)
	if err != nil {
		return nil, err
	}
	var out *llm.SpeechResult
	model, err := router.ExecuteMedia(ctx, s.throttle, router.MediaRequest{
		Chain:   plan.chain,
		KeyName: plan.identity.Name,
		UserID:  router.UserID(plan.attrs, plan.identity.Name),
		TeamID:  plan.identity.TeamID,
		// Input-side estimate only; Settle replaces it with what the vendor
		// billed, which for speech is audio tokens and far larger.
		Estimate:        estimate,
		CircuitBreaker:  s.circuitBreaker,
		UpstreamTimeout: s.upstreamTimeout,
		Cooldown:        plan.cooldown,
		Adapter:         plan.adapter,
		Shadow:          s.speechShadow(plan, speechText, req.GetLanguage(), func() *llm.SpeechResult { return out }),
		Call: func(callCtx context.Context, m *proxydb.Model, adapter llm.ClientAdapter) (llm.TokensUsage, error) {
			synth, ok := adapter.(llm.SpeechSynthesizer)
			if !ok {
				// The capability filter should have excluded this model; if the
				// registry and the adapter disagree, say so rather than panic.
				return llm.TokensUsage{}, status.Errorf(codes.FailedPrecondition,
					"no_capable_model: %s cannot synthesize speech", m.ID)
			}
			res, err := synth.SynthesizeSpeech(callCtx, speechText, req.GetLanguage(), router.UserID(plan.attrs, plan.identity.Name), plan.meta)
			if err != nil {
				return llm.TokensUsage{}, err
			}
			out = res
			return res.Usage, nil
		},
	})
	var used *llm.TokensUsage
	if out != nil {
		used = &out.Usage
	}
	settleKey(used)
	if err != nil {
		return nil, router.ToStatus(err)
	}

	return &pb.SynthesizeSpeechResponse{
		Audio:          out.Audio,
		MimeType:       out.MimeType,
		DurationMs:     int32(out.DurationMs),
		ResolvedModel:  model.ID,
		ResolvedVendor: model.Vendor,
		Usage:          &pb.TokensUsage{Input: int64(out.Usage.Input), Output: int64(out.Usage.Output)},
		MatchedRule:    plan.ruleName,
	}, nil
}

func (s *ProxyServer) GenerateImage(ctx context.Context, req *pb.GenerateImageRequest) (*pb.GenerateImageResponse, error) {
	if req.GetPrompt() == "" {
		return nil, status.Error(codes.InvalidArgument, "bad_request: prompt is empty")
	}
	prompt := req.GetPrompt()
	if s.guardrails != nil && s.guardrails.Enabled {
		var vault *guardrails.TokenVault
		if s.guardrails.PIIAction == guardrails.ActionRedact {
			vault = guardrails.NewTokenVault()
		}
		redacted, _, err := s.guardrails.InspectText(ctx, prompt, vault)
		if err != nil {
			return nil, guardrailStatus(err)
		}
		prompt = redacted
	}
	plan, err := s.planMedia(ctx, req.GetAttributes(), req.GetModelOverride(), modalityImage, registry.CapabilityImage)
	if err != nil {
		return nil, err
	}

	estimate := int64(len([]rune(prompt))/4 + 1)
	settleKey, err := s.admitKey(ctx, plan.identity, estimate)
	if err != nil {
		return nil, err
	}
	var out *llm.ImageResult
	model, err := router.ExecuteMedia(ctx, s.throttle, router.MediaRequest{
		Chain:   plan.chain,
		KeyName: plan.identity.Name,
		UserID:  router.UserID(plan.attrs, plan.identity.Name),
		TeamID:  plan.identity.TeamID,
		// Input-side estimate only; image output tokens dwarf it, so Settle is
		// what makes the budget accounting true.
		Estimate:        estimate,
		CircuitBreaker:  s.circuitBreaker,
		UpstreamTimeout: s.upstreamTimeout,
		Cooldown:        plan.cooldown,
		Adapter:         plan.adapter,
		Call: func(callCtx context.Context, m *proxydb.Model, adapter llm.ClientAdapter) (llm.TokensUsage, error) {
			gen, ok := adapter.(llm.ImageGenerator)
			if !ok {
				return llm.TokensUsage{}, status.Errorf(codes.FailedPrecondition,
					"no_capable_model: %s cannot generate images", m.ID)
			}
			res, err := gen.GenerateImage(callCtx, prompt, router.UserID(plan.attrs, plan.identity.Name), plan.meta)
			if err != nil {
				return llm.TokensUsage{}, err
			}
			out = res
			return res.Usage, nil
		},
	})
	var used *llm.TokensUsage
	if out != nil {
		used = &out.Usage
	}
	settleKey(used)
	if err != nil {
		return nil, router.ToStatus(err)
	}

	return &pb.GenerateImageResponse{
		Image:          out.Data,
		MimeType:       out.MimeType,
		ResolvedModel:  model.ID,
		ResolvedVendor: model.Vendor,
		Usage:          &pb.TokensUsage{Input: int64(out.Usage.Input), Output: int64(out.Usage.Output)},
		MatchedRule:    plan.ruleName,
	}, nil
}

// mediaPlan is everything the two media RPCs resolve identically: who is
// calling, which models may serve it, and the usage attribution to carry.
type mediaPlan struct {
	identity *apikeys.Identity
	chain    []*proxydb.Model
	ruleName string
	attrs    map[string]string
	meta     map[string]string
	adapter  func(m *proxydb.Model) (llm.ClientAdapter, error)
	cooldown router.Cooldown
	// The tts rule's mirror: a model that passes the same filters, or nil.
	shadowModel      *proxydb.Model
	shadowPercentage float64
	shadowEval       bool
}

func (s *ProxyServer) planMedia(ctx context.Context, attrs map[string]string, override, modality string, capabilities ...string) (*mediaPlan, error) {
	id := apikeys.IdentityFrom(ctx)
	if id == nil {
		return nil, status.Error(codes.Unauthenticated, "no identity")
	}
	snap := s.snapshots.Snapshot()
	if !snap.Configured() {
		return nil, router.ToStatus(router.ErrNotConfigured)
	}

	// The modality is the proxy's to state, not the caller's: rules match on it
	// and a caller could otherwise route image work to a speech chain.
	routing := routingAttributes(attrs, id)
	routing[ModalityAttribute] = modality

	var chain []string
	var ruleName string
	var matched *proxydb.Rule
	if override != "" {
		if !id.CanAccessModel(override) {
			return nil, status.Errorf(codes.PermissionDenied, "model %q not allowed for %s", override, id.DeniedBy(override))
		}
		if _, ok := snap.Models[override]; !ok {
			return nil, status.Errorf(codes.InvalidArgument, "bad_request: unknown model %q", override)
		}
		chain = []string{override}
	} else {
		// Only rules that name the modality: a text rule matching on subject
		// alone would otherwise win and yield a chain with nothing capable.
		rule := router.MatchModality(snap, mediaEffort, ModalityAttribute, modality, routing)
		if rule == nil {
			return nil, status.Errorf(codes.FailedPrecondition,
				"no_capable_model: no %s rule configured", modality)
		}
		matched = rule
		canaryKey := router.CanaryKey(routing)
		chain = router.ResolveChain(rule, canaryKey)
		ruleName = rule.Name
	}

	models, err := router.FilterChain(snap, chain, id.KeyID, mediaEffort, false, capabilities...)
	if err != nil {
		return nil, router.ToStatus(err)
	}

	if models, err = teamModels(ctx, id, models); err != nil {
		return nil, err
	}
	restricted := restrictedCall(ctx, id)
	if restricted {
		if models, err = nodeModels(models, modality); err != nil {
			return nil, err
		}
	}

	meta := usageMeta(routing, id)
	if restricted {
		meta[DataClassificationAttribute] = apikeys.DataRestricted
	}
	if ruleName != "" {
		meta["rule"] = ruleName
	}

	plan := &mediaPlan{
		identity: id,
		chain:    models,
		ruleName: ruleName,
		attrs:    routing,
		meta:     meta,
		adapter:  func(m *proxydb.Model) (llm.ClientAdapter, error) { return snap.Adapter(id.KeyID, m) },
		cooldown: s.cooldownFor(snap, id),
	}
	// Only speech mirrors so far; other modalities skip the lookup.
	if modality == modalityTTS && matched != nil && matched.ShadowModel != "" && matched.ShadowPercentage > 0 {
		plan.shadowModel = mediaShadowModel(ctx, snap, id, matched.ShadowModel, modality, capabilities, restricted)
		plan.shadowPercentage, plan.shadowEval = matched.ShadowPercentage, matched.ShadowEval
	}
	return plan, nil
}

// mediaShadowModel is the rule's shadow model if the call could use it as a
// chain model: capable, allowed for the key and team, on a node when restricted.
func mediaShadowModel(ctx context.Context, snap *registry.Snapshot, id *apikeys.Identity, shadow, modality string, caps []string, restricted bool) *proxydb.Model {
	if !id.CanAccessModel(shadow) {
		return nil
	}
	models, err := router.FilterChain(snap, []string{shadow}, id.KeyID, mediaEffort, false, caps...)
	if err != nil || len(models) == 0 {
		return nil
	}
	if models, err = teamModels(ctx, id, models); err != nil || len(models) == 0 {
		return nil
	}
	if restricted {
		if models, err = nodeModels(models, modality); err != nil || len(models) == 0 {
			return nil
		}
	}
	return models[0]
}
