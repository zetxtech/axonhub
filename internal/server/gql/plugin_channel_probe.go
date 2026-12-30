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
)

type pluginChannelProbe struct {
	ChannelID  string `json:"channelID"`
	Key        string `json:"key"`
	Body       string `json:"body"`
	Background bool   `json:"background,omitempty"`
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
	request, err := httpclient.BuildHttpRequest(delegated, prepared.Wire)
	if err != nil {
		return nil, probeError("INVALID_ARGUMENT", "channel request is invalid")
	}
	headers := make(map[string]string, len(request.Header))
	for name, values := range request.Header {
		headers[name] = strings.Join(values, ", ")
	}
	if selected.HTTPClient == nil {
		return nil, probeError("INVALID_STATE", "channel HTTP transport is unavailable")
	}
	fetched, err := h.manager.FetchChannel(delegated, append([]string(nil), row.GrantedNetwork...), plugin.FetchRequest{
		URL: request.URL.String(), Method: request.Method, Headers: headers, Body: string(prepared.Wire.Body),
	}, selected.HTTPClient.GetNativeClient())
	if err != nil {
		return nil, err
	}
	// Return actual transport status and wire evidence even if transformation
	// fails; do not send a second request or try an alternate endpoint.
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
		"apiFormat": prepared.Format.String(),
	}
	if fetched.Status < http.StatusOK || fetched.Status >= http.StatusMultipleChoices {
		return response, nil
	}
	if strings.Contains(strings.ToLower(fetched.Headers["content-type"]), "text/event-stream") {
		decoder := httpclient.NewDefaultSSEDecoder(delegated, io.NopCloser(strings.NewReader(fetched.Body)))
		defer decoder.Close()
		if !prepared.RequestedStream {
			// The channel may require provider-side streaming; aggregate using
			// its native adapter before decoding the canonical non-stream result.
			var chunks []*httpclient.StreamEvent
			for decoder.Next() {
				if item := decoder.Current(); item != nil {
					chunks = append(chunks, item)
				}
			}
			if decoder.Err() != nil {
				return response, nil
			}
			aggregated, _, err := prepared.Outbound.AggregateStreamChunks(delegated, prepared.Wire, chunks)
			if err != nil {
				return response, nil
			}
			normalized, err := prepared.Outbound.TransformResponse(delegated, &httpclient.Response{
				StatusCode: fetched.Status, Headers: http.Header{"Content-Type": {"application/json"}}, Body: aggregated, Request: prepared.Wire,
			})
			if err == nil {
				if converted, err := prepared.Inbound.TransformResponse(delegated, normalized); err == nil && converted != nil && len(converted.Body) <= 2<<20 {
					response["normalizedBody"] = redact(string(converted.Body))
				}
			}
			return response, nil
		}
		normalized, err := prepared.Outbound.TransformStream(delegated, prepared.Wire, decoder)
		if err != nil {
			return response, nil
		}
		defer normalized.Close()
		stream, err := prepared.Inbound.TransformStream(delegated, normalized)
		if err != nil {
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
	rawHeaders := make(http.Header, len(fetched.Headers))
	for name, value := range fetched.Headers {
		rawHeaders.Set(name, value)
	}
	normalized, err := prepared.Outbound.TransformResponse(delegated, &httpclient.Response{
		StatusCode: fetched.Status, Headers: rawHeaders, Body: []byte(fetched.Body), Request: prepared.Wire,
	})
	if err == nil {
		if converted, err := prepared.Inbound.TransformResponse(delegated, normalized); err == nil && converted != nil && len(converted.Body) <= 2<<20 {
			response["normalizedBody"] = redact(string(converted.Body))
		}
	}
	return response, nil
}
