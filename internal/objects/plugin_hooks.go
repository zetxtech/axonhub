package objects

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/looplj/axonhub/llm"
)

// StreamChunkType is one class of unified stream chunk a plugin may subscribe to
// through hooks.streamChunk. Classification happens host-side from the unified
// llm.Response, so a single chunk may match several classes.
type StreamChunkType string

const (
	StreamChunkContent   StreamChunkType = "content"
	StreamChunkReasoning StreamChunkType = "reasoning"
	StreamChunkToolCall  StreamChunkType = "tool_call"
	StreamChunkFinish    StreamChunkType = "finish"
	StreamChunkUsage     StreamChunkType = "usage"
)

// AllStreamChunkTypes is the closed vocabulary accepted by hooks.streamChunk.
func AllStreamChunkTypes() []StreamChunkType {
	return []StreamChunkType{
		StreamChunkContent,
		StreamChunkReasoning,
		StreamChunkToolCall,
		StreamChunkFinish,
		StreamChunkUsage,
	}
}

// ResponseEnabled reports whether onResponse is scheduled by the manifest.
func (h *PluginHooksSpec) ResponseEnabled() bool {
	return h != nil && h.Response
}

// StreamChunkSubscribed reports whether onStreamChunk is scheduled at all.
func (h *PluginHooksSpec) StreamChunkSubscribed() bool {
	return h != nil && len(h.StreamChunk) > 0
}

// SubscribesChunk reports whether the hook declared this chunk class.
func (h *PluginHooksSpec) SubscribesChunk(t StreamChunkType) bool {
	return h != nil && slices.Contains(h.StreamChunk, t)
}

// StreamChunkScope exposes the declared chunk classes for upgrade previews.
func (h *PluginHooksSpec) StreamChunkScope() []string {
	if h == nil {
		return nil
	}
	out := make([]string, 0, len(h.StreamChunk))
	for _, t := range h.StreamChunk {
		out = append(out, string(t))
	}
	return out
}

// decodeResponseFields parses the response and streamChunk hook fields. They are
// switches rather than scoped objects: response is a boolean and streamChunk is a
// non-empty list of chunk classes.
func decodeResponseFields(raw map[string]json.RawMessage, h *PluginHooksSpec) error {
	if value, ok := raw["response"]; ok {
		enabled, err := decodeJSONBool(value, "hooks.response")
		if err != nil {
			return err
		}
		h.Response = enabled
	}
	value, ok := raw["streamChunk"]
	if !ok {
		return nil
	}
	value = bytes.TrimSpace(value)
	if len(value) == 0 || value[0] != '[' {
		return errors.New("hooks.streamChunk must be an array")
	}
	var types []StreamChunkType
	if err := json.Unmarshal(value, &types); err != nil {
		return fmt.Errorf("hooks.streamChunk: %w", err)
	}
	if len(types) == 0 {
		return errors.New("hooks.streamChunk must not be empty")
	}
	seen := map[StreamChunkType]bool{}
	for _, t := range types {
		if !slices.Contains(AllStreamChunkTypes(), t) || seen[t] {
			return fmt.Errorf("hooks.streamChunk: unknown or duplicate value %q", t)
		}
		seen[t] = true
	}
	h.StreamChunk = types
	return nil
}

type PluginRequestHook struct {
	Enabled      bool              `json:"enabled"`
	RequestTypes []llm.RequestType `json:"requestTypes,omitempty"`
}
type PluginAttemptHook struct {
	Enabled    bool            `json:"enabled"`
	APIFormats []llm.APIFormat `json:"apiFormats,omitempty"`
}

func (h *PluginRequestHook) IsEnabled() bool { return h != nil && h.Enabled }
func (h *PluginAttemptHook) IsEnabled() bool { return h != nil && h.Enabled }
func (h *PluginRequestHook) Matches(t llm.RequestType) bool {
	if t == "" {
		t = llm.RequestTypeChat
	}
	return h.IsEnabled() && slices.Contains(h.RequestTypes, t)
}

func (h *PluginAttemptHook) Matches(f llm.APIFormat) bool {
	return h.IsEnabled() && slices.Contains(h.APIFormats, f)
}

func decodeHook[T ~string](data []byte, name, scope string, allowed []T) (bool, []T, error) {
	raw, err := decodeObject(data, name)
	if err != nil {
		return false, nil, err
	}
	if err := rejectUnknownFields(raw, map[string]struct{}{"enabled": {}, scope: {}}, name); err != nil {
		return false, nil, err
	}
	value, ok := raw["enabled"]
	if !ok {
		return false, nil, fmt.Errorf("%s.enabled is required", name)
	}
	enabled, err := decodeJSONBool(value, name+".enabled")
	if err != nil {
		return false, nil, err
	}
	var values []T
	if value, ok := raw[scope]; ok {
		if len(value) == 0 || value[0] != '[' {
			return false, nil, fmt.Errorf("%s.%s must be an array", name, scope)
		}
		if err := json.Unmarshal(value, &values); err != nil {
			return false, nil, fmt.Errorf("%s.%s: %w", name, scope, err)
		}
	}
	if enabled && len(values) == 0 {
		return false, nil, fmt.Errorf("%s.%s must not be empty when enabled", name, scope)
	}
	seen := map[T]bool{}
	for _, v := range values {
		if !slices.Contains(allowed, v) || seen[v] {
			return false, nil, fmt.Errorf("%s.%s: unknown or duplicate value %q", name, scope, v)
		}
		seen[v] = true
	}
	return enabled, values, nil
}

func (h *PluginRequestHook) UnmarshalJSON(data []byte) error {
	enabled, values, err := decodeHook(data, "hooks.request", "requestTypes", llm.AllRequestTypes())
	if err != nil {
		return err
	}
	h.Enabled = enabled
	h.RequestTypes = values
	return nil
}

func (h *PluginAttemptHook) UnmarshalJSON(data []byte) error {
	enabled, values, err := decodeHook(data, "hooks.attempt", "apiFormats", llm.AllAPIFormats())
	if err != nil {
		return err
	}
	h.Enabled = enabled
	h.APIFormats = values
	return nil
}
