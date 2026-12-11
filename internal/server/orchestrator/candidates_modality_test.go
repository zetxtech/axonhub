// Purpose: Verify modality-aware routing and association capability conditions.
// Related files:
//   internal/server/orchestrator/candidates_modality.go
// Rules:
//   .agents/rules/go-general.md

package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

type fakeModalitySource map[string]map[string]struct{}

func (f fakeModalitySource) ModelInputModalities(modelID string) (map[string]struct{}, bool) {
	modalities, ok := f[strings.ToLower(strings.TrimSpace(modelID))]
	return modalities, ok
}

func modalitySet(values ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}

	return set
}

func imageRequest() *llm.Request {
	return &llm.Request{
		Model: "gpt-4",
		Messages: []llm.Message{{Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
			{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/a.png"}},
		}}}},
	}
}

func TestRequestModalityRequirements(t *testing.T) {
	require.Empty(t, requestModalityRequirements(&llm.Request{Model: "gpt-4"}))
	require.Len(t, requestModalityRequirements(imageRequest()), 1)
}

func TestResolveCandidateModalitySupport(t *testing.T) {
	source := fakeModalitySource{
		"ling-flash": modalitySet("text"),
		"ling-vl":    modalitySet("text", "image"),
		"doc-model":  modalitySet("pdf"),
	}

	require.True(t, resolveCandidateModalitySupport(source, []biz.ChannelModelEntry{{ActualModel: "ling-vl"}}).image)
	require.False(t, resolveCandidateModalitySupport(source, []biz.ChannelModelEntry{{ActualModel: "ling-flash"}}).image)
	require.True(t, resolveCandidateModalitySupport(source, []biz.ChannelModelEntry{{ActualModel: "doc-model"}}).document)
	require.False(t, resolveCandidateModalitySupport(source, []biz.ChannelModelEntry{{ActualModel: "unknown-model"}}).image)

	// The request model is used when the entry has no actual upstream model.
	require.True(t, resolveCandidateModalitySupport(source, []biz.ChannelModelEntry{{RequestModel: "ling-vl"}}).image)

	// A nil source reports no known capabilities.
	require.False(t, resolveCandidateModalitySupport(nil, []biz.ChannelModelEntry{{ActualModel: "ling-vl"}}).image)
}

func TestMatchesAssociationWhenModelCapabilityFields(t *testing.T) {
	now := time.Now()
	when := &objects.ModelAssociationWhen{Enabled: true, Condition: &objects.Condition{
		Type: objects.ConditionTypeCondition, Field: objects.ModelAssociationConditionFieldModelSupportsImage, Operator: "eq", Value: true,
	}}

	require.True(t, matchesAssociationWhen(0, false, "", "", requestContentFeatures{}, nil, now, when, candidateModalitySupport{image: true}))
	require.False(t, matchesAssociationWhen(0, false, "", "", requestContentFeatures{}, nil, now, when, candidateModalitySupport{}))
}

func TestFilterCandidatesByUnsupportedModality(t *testing.T) {
	source := fakeModalitySource{
		"text-only": modalitySet("text"),
		"vision":    modalitySet("text", "image"),
	}

	candidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "Text Only"}}, Models: []biz.ChannelModelEntry{{ActualModel: "text-only"}}},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "Vision"}}, Models: []biz.ChannelModelEntry{{ActualModel: "vision"}}},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "Custom"}}, Models: []biz.ChannelModelEntry{{ActualModel: "self-hosted-model"}}},
	}

	req := imageRequest()
	filtered := filterCandidatesByUnsupportedModality(context.Background(), req, candidates, requestModalityRequirements(req), source)

	require.Len(t, filtered, 2)
	require.Equal(t, 2, filtered[0].Channel.ID, "image-capable candidate stays")
	require.Equal(t, 3, filtered[1].Channel.ID, "unknown-capability candidate stays")
}

func TestDefaultSelectorInputModalityFilter(t *testing.T) {
	ctx, client := setupTest(t)

	_, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Text Only Channel").
		SetBaseURL("https://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	channelService := newTestChannelServiceForChannels(client)
	modelService := newTestModelService(client)
	systemService := newTestSystemService(client)

	selector := NewDefaultSelector(channelService, modelService, systemService)
	selector.ModalityCapabilities = fakeModalitySource{"gpt-4": modalitySet("text")}

	// A text request keeps the candidate.
	candidates, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
	require.NoError(t, err)
	require.Len(t, candidates, 1)

	// An image request skips the candidate whose model is known to be text-only.
	candidates, err = selector.Select(ctx, imageRequest())
	require.NoError(t, err)
	require.Empty(t, candidates)
}

func TestDefaultSelectorInputModalityFilterDisabledBySetting(t *testing.T) {
	ctx, client := setupTest(t)

	_, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Text Only Channel").
		SetBaseURL("https://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	channelService := newTestChannelServiceForChannels(client)
	modelService := newTestModelService(client)
	systemService := newTestSystemService(client)

	require.NoError(t, systemService.SetModelSettings(ctx, biz.SystemModelSettings{
		FallbackToChannelsOnModelNotFound: true,
		FilterUnsupportedInputModality:    lo.ToPtr(false),
	}))

	selector := NewDefaultSelector(channelService, modelService, systemService)
	selector.ModalityCapabilities = fakeModalitySource{"gpt-4": modalitySet("text")}

	candidates, err := selector.Select(ctx, imageRequest())
	require.NoError(t, err)
	require.Len(t, candidates, 1, "disabled filtering keeps known text-only candidates")
}
