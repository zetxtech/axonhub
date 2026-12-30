// Responsibility: Execute an authorized, single-channel text probe through the plugin transport.
// Related files:
//   internal/server/gql/plugin_fetch.go
//   internal/server/gql/plugin_call.go
//   internal/server/orchestrator/channel_plugin_probe.go
//   internal/server/plugin/outbound.go
// Plugin network restrictions apply to the transformed target, never to a caller-supplied URL.

package gql

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/plugin"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

type pluginChannelProbe struct {
	ChannelID         string `json:"channelID"`
	Key               string `json:"key"`
	Body              string `json:"body"`
	Background        bool   `json:"background,omitempty"`
	ExpectedAPIFormat string `json:"expectedAPIFormat,omitempty"`
}

func probeError(code, message string) error {
	return &plugin.FetchError{Code: code, Message: message}
}

func (h *pluginFetchHandler) channelProbe(ctx context.Context, row *plugin.LoadedPlugin, input pluginChannelProbe) (map[string]any, error) {
	if h.channels == nil {
		return nil, probeError("INVALID_STATE", "channel probes are unavailable")
	}
	delegated, err := authz.DelegatePlugin(ctx, row.ID, pluginCallCeiling(row.GrantedPermissions))
	if err != nil || !authz.HasScope(delegated, scopes.ScopeReadChannels) || !authz.HasScope(delegated, scopes.ScopeWriteChannels) {
		return nil, probeError("PERMISSION_DENIED", "channel access is not granted")
	}
	gid, err := objects.ParseGUID(input.ChannelID)
	if err != nil || gid.Type != "Channel" || gid.ID <= 0 || strings.TrimSpace(input.Key) == "" || len(input.Body) == 0 || len(input.Body) > 1<<20 {
		return nil, probeError("INVALID_ARGUMENT", "a channel, API key and bounded request body are required")
	}
	db := ent.FromContext(delegated)
	if db == nil {
		return nil, probeError("INVALID_STATE", "channel storage is unavailable")
	}
	entity, err := db.Channel.Get(delegated, gid.ID)
	if err != nil {
		return nil, probeError("PERMISSION_DENIED", "channel access is not granted")
	}
	// Do not broaden the existing explicit API-key capability to hidden OAuth
	// credentials or project-bound private keys.
	if entity.Credentials.IsOAuth() || len(entity.Credentials.VertexAPIKeys) != 0 || len(entity.Credentials.VertexServiceAccounts) != 0 || (entity.Credentials.GCP != nil && strings.TrimSpace(entity.Credentials.GCP.JSONData) != "") {
		return nil, probeError("INVALID_STATE", "the channel uses credentials outside the API-key probe capability")
	}
	selected, err := h.channels.GetChannelWithKey(delegated, gid.ID, input.Key)
	if err != nil {
		return nil, probeError("INVALID_STATE", "channel configuration is unavailable")
	}
	prepared, err := orchestrator.PrepareChannelProbe(delegated, selected, []byte(input.Body))
	if err != nil {
		return nil, probeError("INVALID_ARGUMENT", err.Error())
	}
	executor := &channelProbeExecutor{
		manager: h.manager, granted: append([]string(nil), row.GrantedNetwork...),
		client: selected.HTTPClient, expectedFormat: input.ExpectedAPIFormat,
		selectedFormat: prepared.Format.String(),
	}
	result, processErr := prepared.Process(delegated, executor)
	if executor.fetched == nil {
		if executor.err != nil {
			return nil, executor.err
		}
		return nil, probeError("INVALID_ARGUMENT", "channel request could not be executed")
	}
	fetched := executor.fetched
	// The original provider evidence stays separate from the native pipeline's
	// canonical result, including when the provider returns an error.
	redact := func(s string) string { return strings.ReplaceAll(s, input.Key, "[redacted]") }
	visibleHeaders := make(map[string]string, len(fetched.Headers))
	for name, value := range fetched.Headers {
		switch strings.ToLower(name) {
		case "authorization", "cookie", "set-cookie", "x-api-key", "api-key", "x-goog-api-key":
			continue
		}
		visibleHeaders[name] = redact(value)
	}
	response := map[string]any{
		"status": fetched.Status, "headers": visibleHeaders, "body": redact(fetched.Body),
		"apiFormat": executor.wireFormat,
	}
	if processErr != nil || result == nil || fetched.Status < http.StatusOK || fetched.Status >= http.StatusMultipleChoices {
		return response, nil
	}
	if !result.Stream {
		if result.Response != nil && len(result.Response.Body) <= 2<<20 {
			response["normalizedBody"] = redact(string(result.Response.Body))
		}
		return response, nil
	}
	stream := result.EventStream
	if stream == nil {
		return response, nil
	}
	defer stream.Close()
	var text strings.Builder
	for stream.Next() {
		item := stream.Current()
		if item == nil {
			continue
		}
		if text.Len()+len(item.Type)+len(item.Data)+20 > 2<<20 {
			return response, nil
		}
		if item.Type != "" {
			text.WriteString("event: ")
			text.WriteString(item.Type)
			text.WriteString("\n")
		}
		for _, line := range strings.Split(string(item.Data), "\n") {
			text.WriteString("data: ")
			text.WriteString(line)
			text.WriteString("\n")
		}
		text.WriteString("\n")
	}
	if stream.Err() == nil {
		response["normalizedBody"] = redact(text.String())
	}
	return response, nil
}

// channelProbeExecutor delegates every upstream dispatch to the existing
// permission-checked HTTPS transport. It captures raw evidence but does not
// choose endpoints, map requests, retry, or convert provider responses.
type channelProbeExecutor struct {
	manager        *plugin.Manager
	granted        []string
	client         *httpclient.HttpClient
	expectedFormat string
	selectedFormat string
	wireFormat     string
	fetched        *plugin.FetchResult
	err            error
	dispatched     bool
}

func (e *channelProbeExecutor) capture(ctx context.Context, wire *httpclient.Request) (*httpclient.Response, error) {
	if e.dispatched {
		e.err = probeError("INVALID_STATE", "channel probe attempted another dispatch")
		return nil, e.err
	}
	e.dispatched = true
	if e.client == nil || wire == nil || wire.Method != http.MethodPost {
		e.err = probeError("INVALID_STATE", "channel HTTP transport is unavailable")
		return nil, e.err
	}
	e.wireFormat = wire.APIFormat
	if e.wireFormat == "" {
		e.wireFormat = e.selectedFormat
	}
	if e.expectedFormat != "" && e.expectedFormat != e.wireFormat {
		e.err = probeError("INVALID_ARGUMENT", "channel native protocol changed during the probe")
		return nil, e.err
	}
	request, err := httpclient.BuildHttpRequest(ctx, wire)
	if err != nil {
		e.err = probeError("INVALID_ARGUMENT", "channel request is invalid")
		return nil, e.err
	}
	headers := make(map[string]string, len(request.Header))
	for name, values := range request.Header {
		headers[name] = strings.Join(values, ", ")
	}
	fetched, err := e.manager.FetchChannel(ctx, e.granted, plugin.FetchRequest{
		URL: request.URL.String(), Method: request.Method, Headers: headers, Body: string(wire.Body),
	}, e.client.GetNativeClient())
	if err != nil {
		e.err = err
		return nil, err
	}
	e.fetched = &fetched
	rawHeaders := make(http.Header, len(fetched.Headers))
	for name, value := range fetched.Headers {
		rawHeaders.Set(name, value)
	}
	wire.ObserveResponseHeaders(ctx, rawHeaders)
	if fetched.Status < http.StatusOK || fetched.Status >= http.StatusMultipleChoices {
		return nil, &httpclient.Error{Method: request.Method, StatusCode: fetched.Status, Status: http.StatusText(fetched.Status), Headers: rawHeaders, Body: []byte(fetched.Body)}
	}
	return &httpclient.Response{StatusCode: fetched.Status, Headers: rawHeaders, Body: []byte(fetched.Body), Request: wire}, nil
}

func (e *channelProbeExecutor) Do(ctx context.Context, request *httpclient.Request) (*httpclient.Response, error) {
	return e.capture(ctx, request)
}

func (e *channelProbeExecutor) DoStream(ctx context.Context, request *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error) {
	response, err := e.capture(ctx, request)
	if err != nil {
		return nil, err
	}
	factory := httpclient.ResolveStreamDecoder(request, response.Headers.Get("Content-Type"))
	decoder := factory(ctx, io.NopCloser(strings.NewReader(string(response.Body))))
	return httpclient.WithResponseHeaders(decoder, httpclient.MergeForwardResponseHeaders(nil, response.Headers)), nil
}
