package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/streams"
)

const (
	// responseHookBudget bounds one onResponse call. It is generous on purpose:
	// a hook may run a host-side image generation (ctx.axonhub.images.generate)
	// or another long host operation. A failing or stuck hook only affects the
	// plugin's own response.
	responseHookBudget = 300 * time.Second
	// streamChunkBudget bounds one onStreamChunk call. It matches the response
	// budget because the terminal chunk may trigger the same host operation.
	streamChunkBudget = 300 * time.Second
	// maxStreamChunkCalls caps how many chunks one plugin sees in one request.
	maxStreamChunkCalls = 1000
)

// OnOutboundLlmResponse runs onResponse for every enabled plugin, once per
// successful non-streaming attempt, in priority order. A hook failure keeps the
// value produced by the previous plugin and does not fail the request.
func (h *requestHookMiddleware) OnOutboundLlmResponse(ctx context.Context, response *llm.Response) (*llm.Response, error) {
	if h == nil || h.session == nil || response == nil {
		return response, nil
	}
	return h.session.runResponseHooks(ctx, response), nil
}

func (s *requestHookSession) runResponseHooks(ctx context.Context, response *llm.Response) *llm.Response {
	if s == nil || s.released || s.gen == nil || s.manager == nil || response == nil {
		return response
	}
	for _, item := range s.gen.Plugins() {
		if !hookPlugin(item, onResponseExport) {
			continue
		}
		next, changed := s.callResponseHook(ctx, item, response)
		if !changed || next == nil {
			continue
		}
		response = next
	}
	return response
}

// callResponseHook returns the rewritten response and whether it changed. Any
// failure keeps the caller's value; the circuit already recorded it.
func (s *requestHookSession) callResponseHook(ctx context.Context, item *LoadedPlugin, response *llm.Response) (*llm.Response, bool) {
	before, err := hookResponseJSON(response)
	if err != nil {
		s.manager.noteCallFailure(item.ID)
		return nil, false
	}
	args, err := json.Marshal([]json.RawMessage{before})
	if err != nil {
		s.manager.noteCallFailure(item.ID)
		return nil, false
	}
	var decoded llm.Response
	result, err := s.manager.Invoke(ctx, InvokeRequest{
		InstallationID: item.ID,
		Export:         onResponseExport,
		Args:           args,
		State:          s.states[item.ID],
		Config:         item.Config,
		Timeout:        responseHookBudget,
		Generation:     s.gen,
		BorrowWait:     hookBorrowWait,
		ValidateReturn: func(value json.RawMessage) error {
			output, err := applyHookReturn(before, value)
			if err != nil {
				return err
			}
			if len(output) == 0 {
				return nil
			}
			return json.Unmarshal(output, &decoded)
		},
		HostRequest: s.requestJSON,
		HostAttempt: s.attemptJSON,
	})
	if err != nil {
		s.noteResponseHookError(ctx, item, onResponseExport, err)
		return nil, false
	}
	if len(bytes.TrimSpace(result.Value)) == 0 {
		s.commitState(item.ID, result.State)
		return nil, false
	}
	replacePublicResponse(response, decoded)
	s.commitState(item.ID, result.State)
	return response, true
}

// OnOutboundLlmStream wraps a unified stream so onStreamChunk sees the chunk
// classes each plugin declared. The wrapper owns a pinned generation reference
// for the whole stream lifetime, because OnProcessEnd releases the request
// session before the client consumes the stream.
func (h *requestHookMiddleware) OnOutboundLlmStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*llm.Response], error) {
	if h == nil || h.session == nil || stream == nil {
		return stream, nil
	}
	session := h.session
	if session.released || session.gen == nil || session.manager == nil {
		return stream, nil
	}
	plugins := session.streamSubscribers()
	if len(plugins) == 0 {
		return stream, nil
	}
	if err := session.gen.acquirePinned(); err != nil {
		return stream, nil
	}
	return &responseStream{
		ctx:         ctx,
		stream:      stream,
		manager:     session.manager,
		gen:         session.gen,
		plugins:     plugins,
		states:      session.snapshotStates(),
		hostRequest: session.requestJSON,
		hostAttempt: session.attemptJSON,
		counts:      map[int]int{},
		limited:     map[int]bool{},
	}, nil
}

// streamSubscribers returns the active plugins that declared onStreamChunk, in
// priority order.
func (s *requestHookSession) streamSubscribers() []*LoadedPlugin {
	if s == nil || s.gen == nil {
		return nil
	}
	var out []*LoadedPlugin
	for _, item := range s.gen.Plugins() {
		if hookPlugin(item, onStreamChunkExport) {
			out = append(out, item)
		}
	}
	return out
}

// snapshotStates copies the committed per-plugin states so the stream can keep
// using them after the request session is released.
func (s *requestHookSession) snapshotStates() map[int]json.RawMessage {
	if s == nil || len(s.states) == 0 {
		return map[int]json.RawMessage{}
	}
	out := make(map[int]json.RawMessage, len(s.states))
	for id, state := range s.states {
		out[id] = append(json.RawMessage(nil), state...)
	}
	return out
}

// noteResponseHookError records VM overload without counting a failure. The
// circuit for script errors is recorded inside Invoke.
func (s *requestHookSession) noteResponseHookError(ctx context.Context, item *LoadedPlugin, export string, err error) {
	if item == nil || !errors.Is(err, ErrVMUnavailable) {
		return
	}
	s.manager.addHookCounter(item.ID, true)
	requestID, _ := contexts.GetRequestID(ctx)
	log.Warn(ctx, "plugin hook overloaded",
		log.String("plugin_id", item.PluginID),
		log.String("hook", export),
		log.String("request_id", requestID),
	)
}

// responseStream adapts the unified stream for chunk hooks and forwards the
// optional delivery capabilities the pipeline relies on.
type responseStream struct {
	ctx     context.Context
	stream  streams.Stream[*llm.Response]
	manager *Manager
	gen     *Generation

	plugins []*LoadedPlugin

	states      map[int]json.RawMessage
	hostRequest json.RawMessage
	hostAttempt json.RawMessage

	counts  map[int]int
	limited map[int]bool

	current *llm.Response
	err     error
	closed  bool
}

func (s *responseStream) Next() bool {
	for {
		if !s.stream.Next() {
			s.current = nil
			s.err = s.stream.Err()
			return false
		}
		chunk := s.stream.Current()
		if chunk == nil {
			s.current = nil
			return true
		}
		next, drop := s.runChunkHooks(chunk)
		if drop {
			continue
		}
		s.current = next
		return true
	}
}

func (s *responseStream) Current() *llm.Response { return s.current }
func (s *responseStream) Err() error             { return s.err }

func (s *responseStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	err := s.stream.Close()
	if s.gen != nil {
		s.gen.Release()
		s.gen = nil
	}
	return err
}

// The delivery capabilities are forwarded so the pipeline's accounting and
// terminal-boundary handling keep working through the wrapper. Each method
// degrades to the same default the pipeline uses when the source lacks it.

func (s *responseStream) AcknowledgeDelivery() {
	if observer, ok := s.stream.(streams.DeliveryAcknowledger); ok {
		observer.AcknowledgeDelivery()
	}
}

func (s *responseStream) DeliveryAcknowledged() bool {
	observer, ok := s.stream.(streams.DeliveryAcknowledger)
	return ok && observer.DeliveryAcknowledged()
}

func (s *responseStream) Deliver(ctx context.Context, write func() (bool, error)) error {
	if boundary, ok := s.stream.(streams.DeliveryBoundary); ok {
		return boundary.Deliver(ctx, write)
	}
	terminal, err := write()
	if err == nil && terminal {
		s.AcknowledgeDelivery()
	}
	return err
}

func (s *responseStream) WaitForFinalization() {
	if waiter, ok := s.stream.(streams.FinalizationWaiter); ok {
		waiter.WaitForFinalization()
	}
}

func (s *responseStream) ExpectedStreamChoices() int {
	if choices, ok := s.stream.(interface{ ExpectedStreamChoices() int }); ok {
		return choices.ExpectedStreamChoices()
	}
	return 0
}

func (s *responseStream) runChunkHooks(chunk *llm.Response) (*llm.Response, bool) {
	classes := classifyStreamChunk(chunk)
	if len(classes) == 0 {
		return chunk, false
	}
	for _, item := range s.plugins {
		if !subscribesAnyChunk(item, classes) {
			continue
		}
		if s.counts[item.ID] >= maxStreamChunkCalls {
			if !s.limited[item.ID] {
				s.limited[item.ID] = true
			}
			continue
		}
		s.counts[item.ID]++
		next, drop := s.callChunkHook(item, chunk)
		if drop {
			return nil, true
		}
		if next != nil {
			chunk = next
		}
	}
	return chunk, false
}

// callChunkHook returns the replacement chunk, or drop=true when the plugin
// returned null. Failures keep the current chunk.
func (s *responseStream) callChunkHook(item *LoadedPlugin, chunk *llm.Response) (*llm.Response, bool) {
	before, err := hookResponseJSON(chunk)
	if err != nil {
		s.manager.noteCallFailure(item.ID)
		return nil, false
	}
	args, err := json.Marshal([]json.RawMessage{before})
	if err != nil {
		s.manager.noteCallFailure(item.ID)
		return nil, false
	}
	var decoded llm.Response
	result, err := s.manager.Invoke(s.ctx, InvokeRequest{
		InstallationID: item.ID,
		Export:         onStreamChunkExport,
		Args:           args,
		State:          s.states[item.ID],
		Config:         item.Config,
		Timeout:        streamChunkBudget,
		Generation:     s.gen,
		BorrowWait:     hookBorrowWait,
		ValidateReturn: func(value json.RawMessage) error {
			trimmed := bytes.TrimSpace(value)
			// undefined keeps the chunk; null drops it. Both are valid here.
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				return nil
			}
			output, err := applyHookReturn(before, value)
			if err != nil {
				return err
			}
			if len(output) == 0 {
				return nil
			}
			return json.Unmarshal(output, &decoded)
		},
		HostRequest: s.hostRequest,
		HostAttempt: s.hostAttempt,
	})
	if err != nil {
		s.noteChunkHookError(item, err)
		return nil, false
	}
	trimmed := bytes.TrimSpace(result.Value)
	if bytes.Equal(trimmed, []byte("null")) {
		s.commitChunkState(item.ID, result.State)
		return nil, true
	}
	if len(trimmed) == 0 {
		s.commitChunkState(item.ID, result.State)
		return nil, false
	}
	replacePublicResponse(chunk, decoded)
	s.commitChunkState(item.ID, result.State)
	return chunk, false
}

func (s *responseStream) noteChunkHookError(item *LoadedPlugin, err error) {
	if item == nil || !errors.Is(err, ErrVMUnavailable) {
		return
	}
	s.manager.addHookCounter(item.ID, true)
	requestID, _ := contexts.GetRequestID(s.ctx)
	log.Warn(s.ctx, "plugin hook overloaded",
		log.String("plugin_id", item.PluginID),
		log.String("hook", onStreamChunkExport),
		log.String("request_id", requestID),
	)
}

func (s *responseStream) commitChunkState(installationID int, state json.RawMessage) {
	if s.states == nil {
		s.states = map[int]json.RawMessage{}
	}
	if len(bytes.TrimSpace(state)) == 0 {
		s.states[installationID] = json.RawMessage(`{}`)
		return
	}
	s.states[installationID] = append(json.RawMessage(nil), state...)
}

func subscribesAnyChunk(item *LoadedPlugin, classes map[objects.StreamChunkType]bool) bool {
	if item == nil || item.Manifest.Hooks == nil {
		return false
	}
	for class := range classes {
		if item.Manifest.Hooks.SubscribesChunk(class) {
			return true
		}
	}
	return false
}

// classifyStreamChunk maps one unified chunk to the classes it belongs to. A
// chunk can carry several classes at once.
func classifyStreamChunk(resp *llm.Response) map[objects.StreamChunkType]bool {
	classes := map[objects.StreamChunkType]bool{}
	if resp == nil {
		return classes
	}
	if resp.Usage != nil {
		classes[objects.StreamChunkUsage] = true
	}
	for _, choice := range resp.Choices {
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			classes[objects.StreamChunkFinish] = true
		}
		for _, message := range []*llm.Message{choice.Delta, choice.Message} {
			if message == nil {
				continue
			}
			if messageHasTextContent(message) {
				classes[objects.StreamChunkContent] = true
			}
			if messageHasReasoning(message) {
				classes[objects.StreamChunkReasoning] = true
			}
			if len(message.ToolCalls) > 0 {
				classes[objects.StreamChunkToolCall] = true
			}
		}
	}
	return classes
}

func messageHasTextContent(message *llm.Message) bool {
	if message == nil {
		return false
	}
	if message.Content.Content != nil && *message.Content.Content != "" {
		return true
	}
	return len(message.Content.MultipleContent) > 0
}

func messageHasReasoning(message *llm.Message) bool {
	if message == nil {
		return false
	}
	if message.ReasoningContent != nil && *message.ReasoningContent != "" {
		return true
	}
	return message.Reasoning != nil && *message.Reasoning != ""
}

// hookResponseJSON serializes the response minus the fields plugins must not
// see or rewrite. replacePublicResponse restores them after a rewrite.
func hookResponseJSON(response *llm.Response) ([]byte, error) {
	if response == nil {
		return []byte("null"), nil
	}
	clone := *response
	clone.TransformerMetadata = nil
	clone.RequestType = ""
	clone.APIFormat = ""
	if len(response.Choices) > 0 {
		choices := make([]llm.Choice, len(response.Choices))
		copy(choices, response.Choices)
		for i := range choices {
			choices[i].TransformerMetadata = nil
		}
		clone.Choices = choices
	}
	return json.Marshal(&clone)
}

// replacePublicResponse writes the plugin's replacement into dst while keeping
// the fields that are not delivered to plugins.
func replacePublicResponse(dst *llm.Response, src llm.Response) {
	if dst == nil {
		return
	}
	metadata := dst.TransformerMetadata
	evidence := dst.StreamCompletionEvidence
	audio := dst.SpeechAudioChunk
	requestType := dst.RequestType
	format := dst.APIFormat
	choiceMetadata := map[int]map[string]any{}
	for i, choice := range dst.Choices {
		if choice.TransformerMetadata != nil {
			choiceMetadata[i] = choice.TransformerMetadata
		}
	}

	*dst = src

	dst.TransformerMetadata = metadata
	dst.StreamCompletionEvidence = evidence
	dst.SpeechAudioChunk = audio
	dst.RequestType = requestType
	dst.APIFormat = format
	for i := range dst.Choices {
		if previous, ok := choiceMetadata[i]; ok {
			dst.Choices[i].TransformerMetadata = previous
		}
	}
}
