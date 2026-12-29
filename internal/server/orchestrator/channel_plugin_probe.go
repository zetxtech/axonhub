// Responsibility: Prepare one channel-native probe through existing channel transformers.
// Related files:
//   internal/server/orchestrator/override.go
//   internal/server/orchestrator/transform_options.go
//   internal/server/biz/channel_llm.go
//   internal/server/gql/plugin_channel_probe.go
// Security: the caller owns transport authorization and must not retry another channel.

package orchestrator

import (
	"context"
	"fmt"
	"net/http"

	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

type PreparedChannelProbe struct {
	Wire            *httpclient.Request
	Outbound        transformer.Outbound
	Inbound         transformer.Inbound
	Format          llm.APIFormat
	RequestedStream bool
}

func isChannelProbeTextFormat(format llm.APIFormat) bool {
	switch format {
	case llm.APIFormatOpenAIChatCompletion, llm.APIFormatOpenAIResponse,
		llm.APIFormatAnthropicMessage, llm.APIFormatGeminiContents,
		llm.APIFormatGeminiInteractions, llm.APIFormatOllamaChat,
		llm.APIFormatAiSDKText, llm.APIFormatAiSDKDataStream:
		return true
	}
	return false
}

// PrepareChannelProbe is intentionally limited to a text-generation endpoint
// on the selected channel. It reuses the model mapping, per-model endpoint
// settings, transform options and channel override middlewares; it does not
// enter the router, persistence, automatic retry or billing middleware.
func PrepareChannelProbe(ctx context.Context, ch *biz.Channel, payload []byte) (*PreparedChannelProbe, error) {
	if ch == nil || ch.Channel == nil || ch.RealtimeOnly() {
		return nil, fmt.Errorf("channel has no supported text HTTP endpoint")
	}
	inbound := openai.NewInboundTransformer()
	raw := &httpclient.Request{
		Method:  http.MethodPost,
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body:    payload,
	}
	req, err := inbound.TransformRequest(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("invalid probe request")
	}
	requestedStream := req.Stream != nil && *req.Stream
	if ch.Policies.Stream == objects.CapabilityPolicyForbid && requestedStream {
		return nil, fmt.Errorf("channel policy does not permit streaming")
	}
	if ch.Policies.Stream == objects.CapabilityPolicyRequire {
		req.Stream = new(true)
	}
	originalModel := req.Model
	entry, ok := ch.GetModelEntries()[originalModel]
	if !ok {
		entry, ok = ch.GetDirectModelEntries()[originalModel]
	}
	if !ok || entry.ActualModel == "" {
		return nil, fmt.Errorf("model %s not supported in channel %s", originalModel, ch.Name)
	}
	req.Model = entry.ActualModel
	forced := ch.ForcedAPIFormats(originalModel)
	if len(forced) == 0 && req.Model != originalModel {
		forced = ch.ForcedAPIFormats(req.Model)
	}
	endpoints := ch.ResolveEndpoints()
	candidates := make([]string, 0, len(endpoints))
	if len(forced) != 0 {
		for _, format := range forced {
			for _, endpoint := range endpoints {
				if endpoint.APIFormat == format {
					candidates = append(candidates, format)
					break
				}
			}
		}
	} else {
		for _, endpoint := range endpoints {
			candidates = append(candidates, endpoint.APIFormat)
		}
	}
	var format llm.APIFormat
	for _, candidate := range candidates {
		if isChannelProbeTextFormat(llm.APIFormat(candidate)) {
			format = llm.APIFormat(candidate)
			break
		}
	}
	if format == "" {
		return nil, fmt.Errorf("channel has no supported text HTTP endpoint")
	}
	out, err := biz.BuildOutboundByAPIFormat(ch, format.String())
	if err != nil {
		return nil, fmt.Errorf("channel endpoint transformer is unavailable")
	}
	if _, customized := out.(pipeline.ChannelCustomizedExecutor); customized {
		// The ordinary HTTP Responses adapter only finalizes the prepared HTTP
		// request. Its WebSocket sibling and other custom executors are not
		// safe to run through this single-request HTTP capability.
		if _, ordinaryResponses := out.(*responses.OutboundTransformer); !ordinaryResponses || out.APIFormat() != llm.APIFormatOpenAIResponse {
			return nil, fmt.Errorf("channel requires a special transport outside the plugin HTTP grant")
		}
	}

	req = applyTransformOptions(req, ch.Settings)
	req = applyReasoningEffortMapping(req, ch.Settings)
	// Responses requires at least 16 output tokens. No alternate protocol is
	// attempted when the selected provider rejects an input.
	if format == llm.APIFormatOpenAIResponse {
		if req.MaxCompletionTokens != nil && *req.MaxCompletionTokens < 16 {
			req.MaxCompletionTokens = new(int64(16))
		}
		if req.MaxTokens != nil && *req.MaxTokens < 16 {
			req.MaxTokens = new(int64(16))
		}
	}
	wire, err := out.TransformRequest(ctx, req)
	if err != nil || wire == nil {
		return nil, fmt.Errorf("channel request transformer rejected the probe")
	}
	state := &PersistenceState{
		OriginalModel: originalModel, LlmRequest: req, RawRequest: raw,
		CurrentCandidate: &ChannelModelsCandidate{Channel: ch, APIFormat: format.String()},
	}
	current := &PersistentOutboundTransformer{state: state}
	wire, err = applyOverrideRequestBody(current).OnOutboundRawRequest(ctx, wire)
	if err != nil {
		return nil, fmt.Errorf("channel body override rejected the probe")
	}
	wire, err = applyOverrideRequestHeaders(current).OnOutboundRawRequest(ctx, wire)
	if err != nil {
		return nil, fmt.Errorf("channel header override rejected the probe")
	}
	if finalize, ok := out.(transformer.TransportRequestFinalizer); ok {
		wire = finalize.FinalizeTransportRequest(wire)
	}
	if wire == nil || wire.Method != http.MethodPost {
		return nil, fmt.Errorf("unsupported channel probe method")
	}
	return &PreparedChannelProbe{Wire: wire, Outbound: out, Inbound: inbound, Format: format, RequestedStream: requestedStream}, nil
}
