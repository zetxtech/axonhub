// Responsibility: Select one authorized channel candidate and execute the native pipeline without routing or persistence.
// Related files:
//   internal/server/orchestrator/select_endpoints.go
//   internal/server/orchestrator/outbound.go
//   internal/server/gql/plugin_channel_probe.go
//   llm/pipeline/pipeline.go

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
)

type PreparedChannelProbe struct {
	Format   llm.APIFormat
	raw      *httpclient.Request
	inbound  transformer.Inbound
	outbound *probeOutbound
}

// probeOutbound uses the production candidate request transformer, but keeps
// response conversion and HTTP execution detached from persistence, retries,
// channel health updates and unconstrained transport customization.
type probeOutbound struct {
	transformer.Outbound
	request *PersistentOutboundTransformer
	custom  pipeline.DelegatedHTTPExecutor
}

func (o *probeOutbound) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	o.request.state.LlmRequest = req
	return o.request.TransformRequest(ctx, req)
}

func (o *probeOutbound) CustomizeExecutor(executor pipeline.Executor) pipeline.Executor {
	if o.custom != nil {
		return o.custom.CustomizeExecutor(executor)
	}
	return executor
}

func (p *PreparedChannelProbe) Process(ctx context.Context, executor pipeline.Executor) (*pipeline.Result, error) {
	return pipeline.NewFactory(executor).Pipeline(p.inbound, p.outbound,
		pipeline.WithRetriesDisabled(),
		pipeline.WithMiddlewares(
			applyOverrideRequestBody(p.outbound.request),
			applyOverrideRequestHeaders(p.outbound.request),
			finalizeTransportRequest(p.outbound.request),
		),
	).Process(ctx, p.raw)
}

// PrepareChannelProbe resolves the same model entry, request capability and
// endpoint selector as the normal gateway, then fixes exactly one candidate.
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
	if ch.Policies.Stream == objects.CapabilityPolicyForbid && req.Stream != nil && *req.Stream {
		return nil, fmt.Errorf("channel policy does not permit streaming")
	}
	originalModel := req.Model
	entry, ok := ch.GetModelEntries()[originalModel]
	if !ok {
		entry, ok = ch.GetDirectModelEntries()[originalModel]
	}
	if !ok || entry.ActualModel == "" {
		return nil, fmt.Errorf("model %s not supported in channel %s", originalModel, ch.Name)
	}
	if req.RequestType != llm.RequestTypeChat || !allowsChannelModelForRequest(ch, entry, req.RequestType) {
		return nil, fmt.Errorf("channel model has no supported text HTTP endpoint")
	}
	endpoints := ch.ResolveEndpoints()
	forced := forcedAPIFormatsForCandidate(ch, []biz.ChannelModelEntry{entry}, originalModel)
	if len(forced) > 0 {
		endpoints = FilterEndpointsByAPIFormats(endpoints, forced)
	}
	format := selectEndpointAPIFormat(ctx, ch, endpoints, req, len(forced) > 0)
	if _, ok := llm.CapableAPIFormats(req.RequestType)[format]; !ok {
		return nil, fmt.Errorf("channel has no supported text HTTP endpoint")
	}
	for _, endpoint := range endpoints {
		if endpoint.APIFormat == format && endpoint.Transport == objects.ChannelEndpointTransportWebSocket {
			return nil, fmt.Errorf("channel requires a transport outside the plugin HTTP grant")
		}
	}
	out, err := biz.BuildOutboundByAPIFormat(ch, format)
	if err != nil {
		return nil, fmt.Errorf("channel endpoint transformer is unavailable")
	}
	var custom pipeline.DelegatedHTTPExecutor
	if _, customized := out.(pipeline.ChannelCustomizedExecutor); customized {
		delegated, ok := out.(pipeline.DelegatedHTTPExecutor)
		if !ok || !delegated.SupportsDelegatedHTTPExecutor() {
			return nil, fmt.Errorf("channel requires a transport outside the plugin HTTP grant")
		}
		custom = delegated
	}
	candidate := &ChannelModelsCandidate{Channel: ch, APIFormat: format, Models: []biz.ChannelModelEntry{entry}}
	state := &PersistenceState{
		OriginalModel: originalModel, LlmRequest: req, RawRequest: raw,
		CurrentCandidate:        candidate,
		ChannelModelsCandidates: []*ChannelModelsCandidate{candidate},
	}
	current := &PersistentOutboundTransformer{state: state, wrapped: out}
	return &PreparedChannelProbe{Format: llm.APIFormat(format), raw: raw, inbound: inbound,
		outbound: &probeOutbound{Outbound: out, request: current, custom: custom}}, nil
}
