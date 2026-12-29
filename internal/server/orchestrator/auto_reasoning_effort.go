package orchestrator

import (
	"context"
	"slices"
	"strings"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/pipeline"
)

var supportedAutoReasoningEfforts = map[string]struct{}{
	"max":    {},
	"xhigh":  {},
	"high":   {},
	"medium": {},
	"low":    {},
}

// exactModelLookup checks configured model identities without selecting an
// upstream, retrying a different model, or bypassing access checks.
type exactModelLookup interface {
	HasExactModel(ctx context.Context, modelID string) (bool, error)
}

func hasExactModel(ctx context.Context, selector CandidateSelector, modelID string) (bool, error) {
	if lookup, ok := selector.(exactModelLookup); ok {
		return lookup.HasExactModel(ctx, modelID)
	}
	return false, nil
}

func (s *DefaultSelector) HasExactModel(ctx context.Context, modelID string) (bool, error) {
	if s.ChannelService != nil {
		for _, ch := range s.ChannelService.GetEnabledChannels() {
			if ch.IsModelSupported(modelID) || slices.Contains(ch.SupportedModels, modelID) {
				return true, nil
			}
		}
	}
	if s.ModelService == nil {
		return false, nil
	}
	_, err := s.ModelService.GetModelByModelID(ctx, modelID, model.StatusEnabled)
	if ent.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *SpecifiedChannelSelector) HasExactModel(ctx context.Context, modelID string) (bool, error) {
	return s.ChannelService.HasExactModelForChannelTest(ctx, s.ChannelID.ID, modelID)
}

func (s *SelectedChannelsSelector) HasExactModel(ctx context.Context, modelID string) (bool, error) {
	// A configured identity remains exact even if channel access filters later
	// reject it. Do not reinterpret the rejected identity as a different model.
	return hasExactModel(ctx, s.wrapped, modelID)
}

func (s *LoadBalancedSelector) HasExactModel(ctx context.Context, modelID string) (bool, error) {
	return hasExactModel(ctx, s.wrapped, modelID)
}

func (s *TagsFilterSelector) HasExactModel(ctx context.Context, modelID string) (bool, error) {
	return hasExactModel(ctx, s.wrapped, modelID)
}

func applyAutoReasoningEffort(settings *RequestSettings, selector CandidateSelector) pipeline.Middleware {
	return &autoReasoningEffortMiddleware{
		settings: settings,
		selector: selector,
	}
}

type autoReasoningEffortMiddleware struct {
	pipeline.DummyMiddleware

	settings *RequestSettings
	selector CandidateSelector
}

func (m *autoReasoningEffortMiddleware) Name() string {
	return "auto-reasoning-effort"
}

func (m *autoReasoningEffortMiddleware) OnInboundLlmRequest(ctx context.Context, llmRequest *llm.Request) (*llm.Request, error) {
	if llmRequest == nil || llmRequest.Model == "" {
		return llmRequest, nil
	}

	if !m.settings.ModelSettings.AutoReasoningEffort {
		return llmRequest, nil
	}

	baseModel, reasoningEffort, ok := splitAutoReasoningEffortModel(llmRequest.Model)
	if !ok {
		return llmRequest, nil
	}

	exact, err := hasExactModel(ctx, m.selector, llmRequest.Model)
	if err != nil {
		return nil, err
	}
	if exact {
		return llmRequest, nil
	}

	originalModel := llmRequest.Model
	llmRequest.Model = baseModel
	llmRequest.ReasoningEffort = reasoningEffort

	log.Debug(ctx, "applied auto reasoning effort",
		log.String("original_model", originalModel),
		log.String("normalized_model", baseModel),
		log.String("reasoning_effort", reasoningEffort),
	)

	return llmRequest, nil
}

func splitAutoReasoningEffortModel(model string) (baseModel string, reasoningEffort string, ok bool) {
	lastDash := strings.LastIndex(model, "-")
	if lastDash <= 0 || lastDash == len(model)-1 {
		return "", "", false
	}

	effort := strings.ToLower(model[lastDash+1:])
	if _, supported := supportedAutoReasoningEfforts[effort]; !supported {
		return "", "", false
	}

	if effort == "max" && isQwenMaxModel(model) {
		return "", "", false
	}

	base := model[:lastDash]
	if base == "" {
		return "", "", false
	}

	return base, effort, true
}

func isQwenMaxModel(model string) bool {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if !strings.HasSuffix(normalized, "-max") {
		return false
	}

	if lastSlash := strings.LastIndex(normalized, "/"); lastSlash >= 0 {
		normalized = normalized[lastSlash+1:]
	}

	return strings.HasPrefix(normalized, "qwen")
}
