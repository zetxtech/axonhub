// Responsibility: Verify native channel requests and plugin authorization boundaries.
// Related files:
//   internal/server/gql/plugin_channel_probe.go
//   internal/server/orchestrator/channel_plugin_probe.go
//   internal/server/gql/plugin_fetch_test.go

package gql

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/stretchr/testify/require"
)

func channelProbePackage(t *testing.T, network string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{
		"manifest.json": fmt.Sprintf(`{"schemaVersion":1,"id":"acme.probe","name":"Probe","version":"1.0.0","description":"channel probe","axonhubVersion":"^1.0.0","pluginApiVersion":1,"permissions":["read_channels","write_channels"],"network":[{"regex":%q}],"ui":{"pages":[{"key":"main","entry":"ui/page.html","title":"Probe"}]}}`, network),
		"ui/page.html":  "<html>probe</html>",
	}
	for name, content := range files {
		entry, err := zw.Create(name)
		require.NoError(t, err)
		_, err = io.WriteString(entry, content)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestPluginNativeChannelProbe(t *testing.T) {
	fx := newPluginEndpointFixture(t, "plugin_native_channel_probe")
	type hit struct{ path, body, auth, xkey, query, override, googleKey string }
	hits := make(chan hit, 16)
	var denied atomic.Bool
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hits <- hit{r.URL.Path, string(b), r.Header.Get("Authorization"), r.Header.Get("x-api-key"), r.URL.RawQuery, r.Header.Get("X-Probe-Override"), r.Header.Get("X-Goog-Api-Key")}
		w.Header().Set("Content-Type", "application/json")
		if denied.Load() {
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"error":"denied"}`)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/responses"):
			_, _ = io.WriteString(w, `{"id":"resp_test","object":"response","created_at":1,"status":"completed","model":"model-test","output":[{"type":"message","id":"msg_test","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK","annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`)
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = io.WriteString(w, `{"id":"msg_test","type":"message","role":"assistant","model":"model-test","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`)
		case strings.HasSuffix(r.URL.Path, ":generateContent"):
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4},"modelVersion":"model-test","responseId":"gemini_test"}`)
		case strings.HasSuffix(r.URL.Path, "/interactions"):
			_, _ = io.WriteString(w, `{"id":"interaction_test","model":"model-test","status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"OK"}]}]}`)
		case strings.HasSuffix(r.URL.Path, "/api/chat"):
			if strings.Contains(string(b), `"stream":true`) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = io.WriteString(w, "{\"model\":\"model-test\",\"message\":{\"role\":\"assistant\",\"content\":\"O\"},\"done\":false}\n{\"model\":\"model-test\",\"message\":{\"role\":\"assistant\",\"content\":\"K\"},\"done\":true,\"done_reason\":\"stop\",\"prompt_eval_count\":3,\"eval_count\":1}\n")
			} else {
				_, _ = io.WriteString(w, `{"model":"model-test","message":{"role":"assistant","content":"OK"},"done":true,"done_reason":"stop","prompt_eval_count":3,"eval_count":1}`)
			}
		default:
			_, _ = io.WriteString(w, `{"id":"chatcmpl_test","object":"chat.completion","created":1,"model":"model-test","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
		}
	}))
	defer upstream.Close()
	fx.manager.SetOutboundTransport(upstream.Client().Transport)
	netRule := "^https://.+$"
	installed, err := fx.manager.Install(fx.setupCtx, channelProbePackage(t, netRule), nil, nil)
	require.NoError(t, err)
	grants := []string{"read_channels", "write_channels"}
	require.NoError(t, fx.manager.Enable(fx.setupCtx, installed.Plugin.ID, grants, []string{netRule}))
	create := func(typ channel.Type) int {
		return fx.db.Channel.Create().SetName("probe-" + typ.String()).SetType(typ).
			SetBaseURL(upstream.URL + "/v1").SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-key", GCP: &objects.GCPCredential{}}).
			SetSupportedModels([]string{"model-test"}).SetDefaultTestModel("model-test").SaveX(fx.setupCtx).ID
	}
	body := func(id int) map[string]any {
		return map[string]any{"channelProbe": map[string]any{
			"channelID": fmt.Sprintf("gid://axonhub/Channel/%d", id), "key": "synthetic-key",
			"body": `{"model":"model-test","messages":[{"role":"user","content":"Say OK"}],"max_tokens":16}`,
		}}
	}
	chat := create(channel.TypeOpenai)
	responses := create(channel.TypeOpenaiResponses)
	anthropic := create(channel.TypeAnthropic)
	gemini := create(channel.TypeGemini)
	claudeCode := create(channel.TypeClaudecode)
	openRouter := create(channel.TypeOpenrouter)
	siliconFlow := create(channel.TypeSiliconflow)
	volcano := create(channel.TypeVolcengine)
	zhipu := create(channel.TypeZhipu)
	jina := create(channel.TypeJina)
	ollama := create(channel.TypeOllama)
	interactions := fx.db.Channel.Create().SetName("probe-interactions").SetType(channel.TypeGemini).
		SetBaseURL(upstream.URL + "/v1").SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-key", GCP: &objects.GCPCredential{}}).
		SetSupportedModels([]string{"model-test"}).SetDefaultTestModel("model-test").
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: "gemini/interactions"}}).
		SetSettings(&objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{{Model: "model-test", APIFormats: []string{"gemini/interactions"}, Enabled: new(true)}}}).
		SaveX(fx.setupCtx).ID
	ollamaStream := fx.db.Channel.Create().SetName("probe-ollama-stream").SetType(channel.TypeOllama).
		SetBaseURL(upstream.URL + "/v1").SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-key"}).
		SetSupportedModels([]string{"model-test"}).SetDefaultTestModel("model-test").
		SetPolicies(objects.ChannelPolicies{Stream: objects.CapabilityPolicyRequire}).SaveX(fx.setupCtx).ID
	noStream := fx.db.Channel.Create().SetName("probe-no-stream").SetType(channel.TypeOpenai).
		SetBaseURL(upstream.URL + "/v1").SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-key"}).
		SetSupportedModels([]string{"model-test"}).SetDefaultTestModel("model-test").
		SetPolicies(objects.ChannelPolicies{Stream: objects.CapabilityPolicyForbid}).SaveX(fx.setupCtx).ID
	// A reader cannot turn a granted channel plugin into an evaluator.
	code, _, raw := fx.postFetch(fx.readerToken, "acme.probe", body(chat), "")
	require.Equal(t, http.StatusForbidden, code, raw)
	require.Empty(t, hits)
	bad := body(chat)
	bad["url"] = upstream.URL
	code, _, raw = fx.postFetch(fx.writerToken, "acme.probe", bad, "")
	require.Equal(t, http.StatusBadRequest, code, raw)
	require.Empty(t, hits)
	for _, tt := range []struct {
		id     int
		path   string
		format string
	}{
		{chat, "/chat/completions", "openai/chat_completions"},
		{responses, "/responses", "openai/responses"},
		{anthropic, "/messages", "anthropic/messages"},
		{gemini, ":generateContent", "gemini/contents"},
		{claudeCode, "/messages", "anthropic/messages"},
		{openRouter, "/chat/completions", "openai/chat_completions"},
		{siliconFlow, "/chat/completions", "openai/chat_completions"},
		{volcano, "/chat/completions", "openai/chat_completions"},
		{zhipu, "/chat/completions", "openai/chat_completions"},
		{ollama, "/api/chat", "ollama/chat"},
		{ollamaStream, "/api/chat", "ollama/chat"},
		{interactions, "/interactions", "gemini/interactions"},
		{noStream, "/chat/completions", "openai/chat_completions"},
	} {
		code, payload, raw := fx.postFetch(fx.writerToken, "acme.probe", body(tt.id), "")
		require.Equal(t, http.StatusOK, code, raw)
		require.Equal(t, tt.format, payload["apiFormat"], raw)
		require.Equal(t, float64(200), payload["status"], raw)
		native := <-hits
		require.True(t, strings.HasSuffix(native.path, tt.path), native.path)
		switch tt.id {
		case anthropic, claudeCode:
			require.Contains(t, native.auth+native.xkey, "synthetic-key")
		case gemini, interactions:
			require.Contains(t, native.googleKey+native.query+native.auth, "synthetic-key")
		default:
			require.Equal(t, "Bearer synthetic-key", native.auth)
		}
		require.NotContains(t, raw, "synthetic-key")
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(payload["normalizedBody"].(string)), &parsed))
		require.Contains(t, parsed, "choices")
		require.Contains(t, payload["normalizedBody"], `"OK"`, raw)
		if tt.id == responses {
			require.Contains(t, native.body, `"input"`)
			require.Contains(t, native.body, `"max_output_tokens":16`)
			require.Contains(t, payload["body"], `"object":"response"`)
		}
		require.Empty(t, hits)
	}
	// A native protocol pin must reject any drift before the upstream request.
	pinned := body(responses)
	pinned["channelProbe"].(map[string]any)["expectedAPIFormat"] = "openai/chat_completions"
	code, _, raw = fx.postFetch(fx.writerToken, "acme.probe", pinned, "")
	require.Equal(t, http.StatusBadRequest, code, raw)
	require.Empty(t, hits)
	pinned["channelProbe"].(map[string]any)["expectedAPIFormat"] = "openai/responses"
	code, pinnedPayload, raw := fx.postFetch(fx.writerToken, "acme.probe", pinned, "")
	require.Equal(t, http.StatusOK, code, raw)
	require.Equal(t, "openai/responses", pinnedPayload["apiFormat"])
	require.True(t, strings.HasSuffix((<-hits).path, "/responses"))
	require.Empty(t, hits)
	// Veridrop's canonical structured and function probes must reach the
	// selected Responses endpoint as its real protocol, not Chat Completions.
	for _, fixture := range []struct{ body, kind string }{
		{`{"model":"model-test","messages":[{"role":"user","content":"Return JSON"}],"max_completion_tokens":128,"response_format":{"type":"json_schema","json_schema":{"name":"probe","strict":true,"schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}}}}`, "schema"},
		{`{"model":"model-test","messages":[{"role":"user","content":"Call a tool"}],"max_completion_tokens":128,"tools":[{"type":"function","function":{"name":"get_current_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}],"tool_choice":{"type":"function","function":{"name":"get_current_weather"}}}`, "tool"},
	} {
		pinned["channelProbe"].(map[string]any)["body"] = fixture.body
		code, pinnedPayload, raw = fx.postFetch(fx.writerToken, "acme.probe", pinned, "")
		require.Equal(t, http.StatusOK, code, raw)
		require.Equal(t, "openai/responses", pinnedPayload["apiFormat"])
		actual := <-hits
		require.True(t, strings.HasSuffix(actual.path, "/responses"))
		var wire map[string]any
		require.NoError(t, json.Unmarshal([]byte(actual.body), &wire))
		if fixture.kind == "schema" {
			require.Equal(t, "json_schema", wire["text"].(map[string]any)["format"].(map[string]any)["type"])
		} else {
			choice := wire["tool_choice"].(map[string]any)
			require.Equal(t, "function", choice["type"])
			require.Equal(t, "get_current_weather", choice["name"])
		}
		require.Contains(t, pinnedPayload["body"], `"object":"response"`)
		require.Empty(t, hits)
	}
	// Background sampling uses the same channel transport and does not expose
	// results to a different caller or permit a second request on polling.
	bg := body(responses)
	bg["channelProbe"].(map[string]any)["background"] = true
	code, _, raw = fx.postFetch(fx.readerToken, "acme.probe", bg, "")
	require.Equal(t, http.StatusForbidden, code, raw)
	code, payload, raw := fx.postFetch(fx.writerToken, "acme.probe", bg, "")
	require.Equal(t, http.StatusOK, code, raw)
	require.Equal(t, float64(202), payload["status"], raw)
	var job map[string]string
	require.NoError(t, json.Unmarshal([]byte(payload["body"].(string)), &job))
	require.NotEmpty(t, job["jobID"])
	poll := map[string]any{"channelProbeJob": job["jobID"]}
	code, _, raw = fx.postFetch(fx.ownerToken, "acme.probe", poll, "")
	require.Equal(t, http.StatusNotFound, code, raw)
	require.Eventually(t, func() bool {
		code, p, response := fx.postFetch(fx.writerToken, "acme.probe", poll, "")
		if code != http.StatusOK || p["status"] != float64(200) {
			return false
		}
		var result map[string]map[string]any
		require.NoError(t, json.Unmarshal([]byte(p["body"].(string)), &result))
		require.Equal(t, "openai/responses", result["result"]["apiFormat"], response)
		require.Equal(t, float64(200), result["result"]["status"], response)
		require.NotContains(t, response, "synthetic-key")
		return true
	}, 3*time.Second, 10*time.Millisecond)
	require.True(t, strings.HasSuffix((<-hits).path, "/responses"))
	require.Empty(t, hits)
	// Endpoint overrides, model mappings, and body/header override middleware are
	// read from the chosen channel by the same core helpers.
	custom := fx.db.Channel.Create().SetName("custom-native-probe").SetType(channel.TypeOpenai).
		SetBaseURL(upstream.URL + "/v1").SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-key", GCP: &objects.GCPCredential{}}).
		SetSupportedModels([]string{"actual-test"}).SetDefaultTestModel("model-test").
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: "openai/chat_completions", Path: "/intentional-chat", BaseURL: upstream.URL + "/v1"}}).
		SetSettings(&objects.ChannelSettings{
			ModelMappings:            []objects.ModelMapping{{From: "model-test", To: "actual-test"}},
			HideMappedModels:         true,
			BodyOverrideOperations:   []objects.OverrideOperation{{Op: objects.OverrideOpSet, Path: "temperature", Value: "0.25"}},
			HeaderOverrideOperations: []objects.OverrideOperation{{Op: objects.OverrideOpSet, Path: "X-Probe-Override", Value: "present"}},
		}).SaveX(fx.setupCtx).ID
	code, payload, raw = fx.postFetch(fx.writerToken, "acme.probe", body(custom), "")
	require.Equal(t, http.StatusOK, code, raw)
	require.Equal(t, float64(200), payload["status"], raw)
	native := <-hits
	require.True(t, strings.HasSuffix(native.path, "/intentional-chat"), native.path)
	require.Contains(t, native.body, `"model":"actual-test"`)
	require.Contains(t, native.body, `"temperature":0.25`)
	require.Equal(t, "present", native.override)
	require.Empty(t, hits)

	// Direct IDs hidden from normal routing remain valid for an explicit channel test.
	for _, model := range []string{"actual-test", "actual-test-obsolete"} {
		req := body(custom)
		req["channelProbe"].(map[string]any)["body"] = fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Say OK"}],"max_tokens":16}`, model)
		code, payload, raw = fx.postFetch(fx.writerToken, "acme.probe", req, "")
		if model == "actual-test" {
			require.Equal(t, http.StatusOK, code, raw)
			require.Equal(t, float64(200), payload["status"], raw)
			require.Contains(t, (<-hits).body, `"model":"actual-test"`)
		} else {
			require.Equal(t, http.StatusBadRequest, code, raw)
			require.Contains(t, raw, "not supported in channel")
			require.Empty(t, hits, "unconfigured models must not reach another upstream or channel")
		}
	}

	code, _, raw = fx.postFetch(fx.writerToken, "acme.probe", body(jina), "")
	require.Equal(t, http.StatusBadRequest, code, raw)
	require.Empty(t, hits, "non-text service must not receive a text probe")
	denied.Store(true)
	for _, tt := range []struct {
		id           int
		path, format string
	}{
		{chat, "/chat/completions", "openai/chat_completions"},
		{responses, "/responses", "openai/responses"},
		{anthropic, "/messages", "anthropic/messages"},
		{gemini, ":generateContent", "gemini/contents"},
		{claudeCode, "/messages", "anthropic/messages"},
		{openRouter, "/chat/completions", "openai/chat_completions"},
		{siliconFlow, "/chat/completions", "openai/chat_completions"},
		{volcano, "/chat/completions", "openai/chat_completions"},
		{zhipu, "/chat/completions", "openai/chat_completions"},
	} {
		code, payload, raw := fx.postFetch(fx.writerToken, "acme.probe", body(tt.id), "")
		require.Equal(t, http.StatusOK, code, raw)
		require.Equal(t, float64(403), payload["status"], raw)
		require.Equal(t, tt.format, payload["apiFormat"], raw)
		require.NotContains(t, payload, "normalizedBody")
		require.True(t, strings.HasSuffix((<-hits).path, tt.path), raw)
		require.Empty(t, hits, "no alternate endpoint or retry")
	}
	require.NoError(t, fx.manager.Enable(fx.setupCtx, installed.Plugin.ID, grants, []string{}))
	require.NoError(t, fx.manager.Refresh(fx.setupCtx))
	code, _, raw = fx.postFetch(fx.writerToken, "acme.probe", body(chat), "")
	require.Equal(t, http.StatusForbidden, code, raw)
	require.Empty(t, hits)
}
