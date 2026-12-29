package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestAutoReasoningEffortPreservesConfiguredModels(t *testing.T) {
	ctx, client := setupTest(t)
	models := []string{"native-low", "native-medium", "native-high", "native-xhigh", "native-max", "fallback", "literal-hidden-high"}
	enabled := client.Channel.Create().
		SetName("native-suffix-models").
		SetType(channel.TypeOpenai).
		SetStatus(channel.StatusEnabled).
		SetCredentials(objects.ChannelCredentials{APIKey: "synthetic"}).
		SetSupportedModels(models).
		SetDefaultTestModel("native-high").
		SetSettings(&objects.ChannelSettings{
			ModelMappings: []objects.ModelMapping{
				{From: "literal-alias-high", To: "literal-hidden-high"},
			},
			HideMappedModels: true,
		}).SaveX(ctx)
	client.Model.Create().
		SetDeveloper("fixture-developer").
		SetModelID("catalog-xhigh").
		SetType(model.TypeChat).
		SetName("Catalog model").
		SetIcon("fixture").
		SetGroup("fixture").
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{}).
		SetStatus(model.StatusEnabled).
		SaveX(ctx)
	channelService := newTestChannelServiceForChannels(client)
	t.Cleanup(channelService.Stop)
	channelService.SetEnabledChannelsForTest([]*biz.Channel{{Channel: enabled}})
	defaultSelector := NewDefaultSelector(channelService, newTestModelService(client), newTestSystemService(client))
	settings := &RequestSettings{ModelSettings: biz.SystemModelSettings{AutoReasoningEffort: true}}
	middleware := applyAutoReasoningEffort(settings, defaultSelector)
	for _, name := range append(append([]string{}, models...), "literal-alias-high", "catalog-xhigh") {
		t.Run(name, func(t *testing.T) {
			request := &llm.Request{Model: name, ReasoningEffort: "medium"}
			actual, err := middleware.OnInboundLlmRequest(ctx, request)
			require.NoError(t, err)
			require.Equal(t, name, actual.Model)
			require.Equal(t, "medium", actual.ReasoningEffort)
		})
	}
	// A previously valid shorthand still works when there is no exact identity.
	request := &llm.Request{Model: "fallback-high", ReasoningEffort: "low"}
	actual, err := middleware.OnInboundLlmRequest(ctx, request)
	require.NoError(t, err)
	require.Equal(t, "fallback", actual.Model)
	require.Equal(t, "high", actual.ReasoningEffort)

	// The presence check must not turn a disallowed exact model into an allowed base.
	normalized, err := applyAutoReasoningEffort(settings, WithSelectedChannelsSelector(defaultSelector, []int{999})).
		OnInboundLlmRequest(ctx, &llm.Request{Model: "native-high"})
	require.NoError(t, err)
	require.Equal(t, "native-high", normalized.Model)
	require.Empty(t, normalized.ReasoningEffort)
	inbound := &PersistentInboundTransformer{state: &PersistenceState{
		APIKey: &ent.APIKey{Profiles: &objects.APIKeyProfiles{
			ActiveProfile: "test",
			Profiles:      []objects.APIKeyProfile{{Name: "test", ModelIDs: []string{"native"}}},
		}},
	}}
	_, err = checkApiKeyModelAccess(inbound).OnInboundLlmRequest(ctx, normalized)
	require.ErrorIs(t, err, biz.ErrInvalidModel)
}

func TestAutoReasoningEffortSelectedChannelPreservesLiteralModel(t *testing.T) {
	ctx, client := setupTest(t)
	ctx = contexts.WithProjectID(ctx, createTestProject(t, ctx, client).ID)
	type capturedRequest struct {
		Model  string
		Effort string
	}
	requests := make(chan capturedRequest, 16)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model  string `json:"model"`
			Effort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		requests <- capturedRequest{Model: request.Model, Effort: request.Effort}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "test", "model": request.Model,
			"choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "hello"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	t.Cleanup(upstream.Close)
	const literal = "[0.03][official]gemini-4-neon-high"
	const base = "[0.03][official]gemini-4-neon"
	ch := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("literal model").
		SetStatus(channel.StatusDisabled).
		SetBaseURL(upstream.URL + "/v1").
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{"synthetic-key-1", "synthetic-key-2"}}).
		SetSupportedModels([]string{literal}).
		SetDefaultTestModel(literal).
		SetSettings(&objects.ChannelSettings{
			ModelMappings:    []objects.ModelMapping{{From: "neon-c", To: literal}},
			HideMappedModels: true,
		}).SaveX(ctx)
	other := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("base model only").
		SetStatus(channel.StatusEnabled).
		SetBaseURL(upstream.URL + "/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-key"}).
		SetSupportedModels([]string{base}).
		SetDefaultTestModel(base).
		SaveX(ctx)
	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)
	require.NoError(t, systemService.SetModelSettings(ctx, biz.SystemModelSettings{AutoReasoningEffort: true}))
	require.NoError(t, systemService.SetRetryPolicy(ctx, &biz.RetryPolicy{}))
	protection := biz.NewPromptProtectionRuleService(biz.PromptProtectionRuleServiceParams{Ent: client})
	t.Cleanup(protection.Stop)
	p := NewTestChannelOrchestrator(channelService, requestService, systemService, usageLogService, protection, httpclient.NewHttpClient())
	id := objects.GUID{Type: "Channel", ID: ch.ID}
	result, err := p.TestChannel(ctx, id, nil, nil)
	require.NoError(t, err)
	require.True(t, result.Success, "%s", lo.FromPtr(result.Error))
	require.Equal(t, capturedRequest{Model: literal}, <-requests)
	result, err = p.TestChannel(ctx, id, new("neon-c"), nil)
	require.NoError(t, err)
	require.True(t, result.Success, "%s", lo.FromPtr(result.Error))
	require.Equal(t, capturedRequest{Model: literal}, <-requests)
	keyResult, err := p.TestSingleAPIKey(ctx, id, "synthetic-key-2", nil, nil)
	require.NoError(t, err)
	require.True(t, keyResult.Success, "%s", lo.FromPtr(keyResult.Error))
	require.Equal(t, capturedRequest{Model: literal}, <-requests)
	batch, err := p.TestChannelAPIKeys(ctx, id, nil, nil)
	require.NoError(t, err)
	require.Equal(t, 2, batch.SuccessCount)
	require.Equal(t, capturedRequest{Model: literal}, <-requests)
	require.Equal(t, capturedRequest{Model: literal}, <-requests)
	// Exact lookup for an explicitly selected channel is scoped to that
	// channel, so the same suffix can still be shorthand on another channel.
	result, err = p.TestChannel(ctx, objects.GUID{Type: "Channel", ID: other.ID}, new(literal), nil)
	require.NoError(t, err)
	require.True(t, result.Success, "%s", lo.FromPtr(result.Error))
	require.Equal(t, capturedRequest{Model: base, Effort: "high"}, <-requests)
	require.Empty(t, requests)
}

func TestAutoReasoningEffortDoesNotNormalizeWhenExactLookupFails(t *testing.T) {
	ctx, client := setupTest(t)
	channelService := newTestChannelServiceForChannels(client)
	t.Cleanup(channelService.Stop)
	selector := NewSpecifiedChannelSelector(channelService, objects.GUID{Type: "Channel", ID: 99999})
	middleware := applyAutoReasoningEffort(&RequestSettings{ModelSettings: biz.SystemModelSettings{AutoReasoningEffort: true}}, selector)
	request := &llm.Request{Model: "nonexistent-high"}
	actual, err := middleware.OnInboundLlmRequest(ctx, request)
	require.Error(t, err)
	require.Nil(t, actual)
	require.Equal(t, "nonexistent-high", request.Model)
	// Explicitly disabled normalization performs no lookup.
	actual, err = applyAutoReasoningEffort(&RequestSettings{}, selector).OnInboundLlmRequest(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, "nonexistent-high", actual.Model)
}
