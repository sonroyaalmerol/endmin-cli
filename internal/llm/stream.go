package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/wire"
)

var readers = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 64<<10) }}

const eventStreamAccept = "text/event-stream, application/json"

// DefaultStreamIdleTimeout bounds the silence between two SSE events. A stream
// that stops sending without closing the connection would otherwise hang until
// the ten-minute completion deadline, so the idle timeout turns a stalled
// provider into a retryable error.
const DefaultStreamIdleTimeout = 90 * time.Second

var (
	ErrStreamIdle       = errors.New("llm: the stream went idle")
	ErrStreamIncomplete = errors.New("llm: the stream ended before a terminal event")
)

// streamIdleReader cancels the attempt context when no byte arrives within the
// idle window. Any data — a chunk, a comment, a ping — resets the timer, so a
// provider that keeps the connection warm is never interrupted.
type streamIdleReader struct {
	body    io.Reader
	timeout time.Duration
	timer   *time.Timer
	fired   atomic.Bool
	alive   func()
}

func newStreamIdleReader(body io.Reader, timeout time.Duration, cancel context.CancelFunc, alive func()) *streamIdleReader {
	reader := &streamIdleReader{body: body, timeout: timeout, alive: alive}
	if timeout > 0 && cancel != nil {
		reader.timer = time.AfterFunc(timeout, func() {
			reader.fired.Store(true)
			cancel()
		})
	}
	return reader
}

func (r *streamIdleReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if n > 0 && r.timer != nil {
		r.timer.Reset(r.timeout)
	}
	if n > 0 && r.alive != nil {
		r.alive()
	}
	if err != nil && r.fired.Load() && errors.Is(err, context.Canceled) {
		return n, ErrStreamIdle
	}
	return n, err
}

func (r *streamIdleReader) stop() {
	if r.timer != nil {
		r.timer.Stop()
	}
}

// idleTimeout reports the configured SSE idle window, defaulting when unset.
func (c *Client) idleTimeout() time.Duration {
	if c.StreamIdleTimeout > 0 {
		return c.StreamIdleTimeout
	}
	return DefaultStreamIdleTimeout
}

type wireToolCallDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type wireStreamDelta struct {
	Content          string              `json:"content"`
	Reasoning        string              `json:"reasoning"`
	ReasoningContent string              `json:"reasoning_content"`
	ToolCalls        []wireToolCallDelta `json:"tool_calls"`
}

type wireStreamChunk struct {
	Choices []struct {
		Delta        wireStreamDelta `json:"delta"`
		FinishReason string          `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error"`
}

// Stream asks for an answer in pieces, so that a provider that has gone silent
// is noticed within the idle timeout and not at the end of the whole deadline.
// onDelta gets the text as it arrives; without one, a stream that breaks off
// is asked for again, as nobody has seen its start.
func (c *Client) Stream(ctx context.Context, req ChatRequest, onDelta func(Delta)) (ChatResponse, error) {
	return c.atEffort(ctx, req, func(ctx context.Context, req ChatRequest) (ChatResponse, error) {
		resp, err := c.stream(ctx, c.withSight(ctx, req), onDelta)
		if c.refusedImages(req, err) {
			return c.stream(ctx, c.withSight(ctx, req), onDelta)
		}
		return resp, err
	})
}

func (c *Client) stream(ctx context.Context, req ChatRequest, onDelta func(Delta)) (ChatResponse, error) {
	req.Messages = gateMessages(ctx, c.Gate, req.Model, req.Messages)
	prepared, err := c.prepare(ctx, req, true)
	if err != nil {
		return ChatResponse{}, err
	}
	started := time.Now()
	recorder := metrics.OrNop(c.Metrics)
	var last error
	var lastTTFT time.Duration
	recoveredVersion := false
	for attempt := 0; ; {
		response, ttft, retry, delay, err := c.streamAttempt(ctx, prepared, onDelta, started)
		if err == nil {
			recorder.RecordCall(ctx, callRecord(req, response, started, ttft))
			return response, nil
		}
		last = err
		lastTTFT = ttft
		if floor, ok := claudeCodeVersionRefusal(prepared, err); ok {
			// A version refusal is deterministic, so retry once with the
			// required version without waiting, spending retries or recording
			// a retry.
			if recoveredVersion {
				last = versionTooOldHint(err)
				break
			}
			recoveredVersion = true
			prepared, err = c.recoverVersion(ctx, req, true, floor, last)
			if err != nil {
				last = err
				break
			}
			continue
		}
		if !retry || attempt >= maxRetries {
			break
		}
		if delay <= 0 {
			delay = backoff(attempt)
		}
		recorder.RecordRetry(ctx, retryRecord(req, last, attempt+1, delay))
		if err := c.wait(ctx, delay); err != nil {
			last = errors.Join(last, err)
			break
		}
		attempt++
	}
	recorder.RecordCall(ctx, failedCallRecord(req, prepared, last, started, lastTTFT))
	return ChatResponse{}, last
}

func (c *Client) streamAttempt(ctx context.Context, prepared preparedRequest, onDelta func(Delta), started time.Time) (ChatResponse, time.Duration, bool, time.Duration, error) {
	req, cancel, err := newAttemptRequest(ctx, prepared, eventStreamAccept)
	if err != nil {
		return ChatResponse{}, 0, false, 0, err
	}
	defer cancel()
	// delivered counts the deltas handed to the caller. A failure before the
	// first one is invisible to the caller, so replaying the request is safe;
	// after that point a retry would duplicate text on screen.
	delivered := 0
	var ttft time.Duration
	emit := func(delta Delta) {
		// TTFT is measured even when the caller asked for no deltas, so a
		// non-streaming caller still sees the stream's first-token latency.
		if ttft == 0 && (delta.Content != "" || delta.Reasoning != "") {
			ttft = time.Since(started)
		}
		if onDelta == nil {
			return
		}
		delivered++
		onDelta(delta)
	}
	resp, err := prepared.doer.Do(req)
	if err != nil {
		return ChatResponse{}, 0, retryableTransport(err), 0, fmt.Errorf("llm: send the request: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		closeErr := resp.Body.Close()
		if readErr != nil {
			return ChatResponse{}, 0, false, 0, fmt.Errorf("llm: read the response: %w", readErr)
		}
		if closeErr != nil {
			return ChatResponse{}, 0, false, 0, fmt.Errorf("llm: close the response: %w", closeErr)
		}
		retry, delay, err := statusError(resp, data)
		return ChatResponse{}, 0, retry, delay, err
	}
	if !isEventStream(resp.Header.Get("Content-Type")) {
		data, readErr := readLimited(resp.Body)
		if err := closeStreamBody(resp.Body, readErr); err != nil {
			return ChatResponse{}, 0, false, 0, err
		}
		response, err := decodedResponse(prepared.compat, data)
		if err != nil {
			return ChatResponse{}, 0, false, 0, err
		}
		// The whole answer arrives at once, so the response decode is the
		// first token's arrival.
		ttft = time.Since(started)
		emitResponse(response, emit)
		return response, ttft, false, 0, nil
	}
	body := newStreamIdleReader(resp.Body, c.idleTimeout(), cancel, prepared.alive)
	defer body.stop()
	response, readErr := readStreamResponse(prepared.compat, body, emit)
	if err := closeStreamBody(resp.Body, readErr); err != nil {
		return ChatResponse{}, ttft, retryableStream(err, delivered), 0, err
	}
	return response, ttft, false, 0, nil
}

// retryableStream reports whether a failed stream attempt may be replayed. A
// stream that already reached the caller cannot be retried: the caller would
// see the text twice. A stalled or truncated stream that never produced a
// delta is indistinguishable from an early transport failure, so it is worth
// another attempt.
func retryableStream(err error, delivered int) bool {
	if delivered > 0 || errors.Is(err, ErrResponseTooLarge) || errors.Is(err, errStreamTooLarge) {
		return false
	}
	if errors.Is(err, ErrStreamIdle) || errors.Is(err, ErrStreamIncomplete) {
		return true
	}
	return retryableTransport(err)
}

// readStreamResponse picks the event-stream decoder for the negotiated
// dialect.
func readStreamResponse(compat providerCompat, body io.Reader, onDelta func(Delta)) (ChatResponse, error) {
	if compat.IsAnthropic() {
		return readAnthropicEventStream(body, onDelta)
	}
	return readEventStream(body, onDelta)
}

func closeStreamBody(body io.ReadCloser, readErr error) error {
	closeErr := body.Close()
	if readErr == nil && closeErr == nil {
		return nil
	}
	if readErr != nil && !errors.Is(readErr, ErrResponseTooLarge) {
		readErr = fmt.Errorf("llm: read the response: %w", readErr)
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("llm: close the response: %w", closeErr)
	}
	return errors.Join(readErr, closeErr)
}

func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxResponseBytes {
		return nil, ErrResponseTooLarge
	}
	return data, nil
}

func emitResponse(response ChatResponse, onDelta func(Delta)) {
	if response.Reasoning != "" {
		onDelta(Delta{Reasoning: response.Reasoning})
	}
	if response.Content != "" {
		onDelta(Delta{Content: response.Content})
	}
}

func isEventStream(contentType string) bool {
	return strings.Contains(strings.ToLower(contentType), "event-stream")
}

// Providers repeat the model, request ID and usage on every token. Bound
// that wire traffic separately from the output we accumulate in memory.
const maxStreamBytes = 64 << 20

var errStreamTooLarge = fmt.Errorf("llm: event stream exceeds %d MiB", maxStreamBytes>>20)

type streamState struct {
	outputBytes int
	content     []byte
	reasoning   []byte
	calls       []ToolCall
	// args are the calls' arguments, built in place: they come in many
	// small deltas, and adding each to a string would copy all before it.
	args       [][]byte
	renumbered bool // the provider reuses call indexes
	finish     string
	// usage merges every usage chunk cumulatively: a provider may send the
	// prompt counts early and the completion counts in the final chunk.
	usage     map[string]json.RawMessage
	sawChoice bool
	// chunk is decoded into again for every event, so that its choices are
	// allocated once per stream, not once per delta.
	chunk wireStreamChunk
}

// response is the answer, handed over: the state is not used after it.
func (s *streamState) response() ChatResponse {
	for i := range s.calls {
		s.calls[i].Arguments = borrow.Own(s.args[i])
	}
	return ChatResponse{
		Content:      borrow.Own(s.content),
		Reasoning:    borrow.Own(s.reasoning),
		ToolCalls:    s.namedCalls(),
		FinishReason: s.finish,
		Usage:        mergeUsage(s.usage),
	}
}

// mergeUsage folds one usage object into the accumulated map, keeping any
// field the new chunk omits and ignoring nulls, so a later partial usage chunk
// cannot erase the counts an earlier one reported.
// accumulateUsage folds one raw usage object into usage, allocating it on first use.
// message_delta repeats the prompt counts as nulls or zeros; skipping those is
// what keeps the merge cumulative.
func accumulateUsage(usage *map[string]json.RawMessage, raw json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return
	}
	if *usage == nil {
		*usage = make(map[string]json.RawMessage, len(fields))
	}
	mergeUsageFields(*usage, fields)
}

// mergeUsageFields folds one decoded usage object into an accumulated map.
// Nulls are ignored, and a count repeated as zero never overwrites a non-zero
// value an earlier chunk reported, so a provider that sends the prompt counts
// first and the completion counts last cannot erase the earlier split.
func mergeUsageFields(dest, fields map[string]json.RawMessage) {
	for key, value := range fields {
		if isNullRaw(value) {
			continue
		}
		existing, ok := dest[key]
		// A nested object such as Anthropic's cache_creation must merge field by
		// field: replacing it whole would let a later delta's zeroed 5m/1h counts
		// erase the counts message_start reported.
		if ok && isJSONObject(existing) && isJSONObject(value) {
			if mergeRawObjects(dest, key, existing, value) {
				continue
			}
		}
		if ok && isZeroCount(value) && !isZeroCount(existing) {
			continue
		}
		dest[key] = value
	}
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

func mergeRawObjects(dest map[string]json.RawMessage, key string, existing, value json.RawMessage) bool {
	var existingFields, newFields map[string]json.RawMessage
	if json.Unmarshal(existing, &existingFields) != nil || json.Unmarshal(value, &newFields) != nil {
		return false
	}
	mergeUsageFields(existingFields, newFields)
	merged, err := json.Marshal(existingFields)
	if err != nil {
		return false
	}
	dest[key] = merged
	return true
}

// isNullRaw reports whether a raw JSON value is absent or null.
func isNullRaw(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

// isZeroCount reports whether a raw JSON value is the number zero. A nested
// object or a non-numeric value is never a zero count.
func isZeroCount(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '{' || trimmed[0] == '[' || trimmed[0] == '"' {
		return false
	}
	var number float64
	if err := json.Unmarshal(trimmed, &number); err != nil {
		return false
	}
	return number == 0
}

// mergeUsage renders an accumulated usage map back into a payload.
func mergeUsage(fields map[string]json.RawMessage) json.RawMessage {
	if len(fields) == 0 {
		return nil
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return nil
	}
	return data
}

func (s *streamState) apply(payload []byte, onDelta func(Delta)) error {
	// Reuse the first choice's tool slice across argument fragments. Clear
	// decoded fields so an omitted name, index or argument stays absent.
	choices := s.chunk.Choices
	if len(choices) > 0 {
		calls := choices[0].Delta.ToolCalls
		clear(calls)
		clear(choices)
		choices[0].Delta.ToolCalls = calls[:0]
	}
	s.chunk = wireStreamChunk{Choices: choices[:0]}
	chunk := &s.chunk
	if err := base.Unmarshal(payload, chunk); err != nil {
		return fmt.Errorf("llm: decode the response: %w", err)
	}
	if chunk.Error != nil {
		return streamChunkError(chunk.Error)
	}
	accumulateUsage(&s.usage, chunk.Usage)
	if len(chunk.Choices) == 0 {
		return nil
	}
	s.sawChoice = true
	choice := chunk.Choices[0]
	if choice.FinishReason != "" {
		s.finish = choice.FinishReason
	}

	reasoning := choice.Delta.Reasoning
	if reasoning == "" {
		reasoning = choice.Delta.ReasoningContent
	}
	s.outputBytes += len(reasoning) + len(choice.Delta.Content)
	for _, call := range choice.Delta.ToolCalls {
		s.outputBytes += len(call.ID) + len(call.Function.Name) + len(call.Function.Arguments)
	}
	if s.outputBytes > maxResponseBytes {
		return ErrResponseTooLarge
	}
	s.mergeCalls(choice.Delta.ToolCalls)
	if reasoning != "" {
		s.reasoning = append(s.reasoning, reasoning...)
		onDelta(Delta{Reasoning: reasoning})
	}
	if choice.Delta.Content != "" {
		s.content = append(s.content, choice.Delta.Content...)
		onDelta(Delta{Content: choice.Delta.Content})
	}
	return nil
}

// streamChunkError turns an in-stream error object into an error. A provider
// that only fills type and code still deserves a diagnostic, so the message
// falls back to those fields rather than reporting an empty error.
func streamChunkError(errChunk *struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code"`
}) error {
	message := strings.TrimSpace(errChunk.Message)
	if message == "" {
		message = strings.TrimSpace(errChunk.Type)
	}
	if message == "" {
		message = strings.TrimSpace(codeText(errChunk.Code))
	}
	if message == "" {
		message = "the provider reported an error"
	}
	return fmt.Errorf("%w: %s", ErrProviderError, message)
}

// codeText renders an error code that is either a string or a number.
func codeText(code any) string {
	switch value := code.(type) {
	case nil:
		return ""
	case string:
		return value
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return fmt.Sprintf("%v", value)
	}
}

func (s *streamState) mergeCalls(deltas []wireToolCallDelta) {
	for _, delta := range deltas {
		if delta.Index < 0 {
			continue
		}
		for len(s.calls) <= delta.Index {
			s.calls = append(s.calls, ToolCall{})
			s.args = append(s.args, nil)
		}
		at := s.slot(delta)
		call := &s.calls[at]
		if delta.ID != "" {
			call.ID = delta.ID
		}
		if delta.Function.Name != "" {
			call.Name = delta.Function.Name
		}
		s.args[at] = append(s.args[at], delta.Function.Arguments...)
	}
}

// slot is where delta's call is kept. Some providers number every parallel
// call 0, so a new id and name under a used index start a call of their own.
func (s *streamState) slot(delta wireToolCallDelta) int {
	at := delta.Index
	if s.renumbered {
		at = len(s.calls) - 1
	}
	call := &s.calls[at]
	if delta.ID == "" || delta.Function.Name == "" || call.Name == "" || call.ID == "" || call.ID == delta.ID {
		return at
	}
	s.renumbered = true
	s.calls = append(s.calls, ToolCall{})
	s.args = append(s.args, nil)
	return len(s.calls) - 1
}

// named returns the accumulated calls that carry a name, dropping the
// nameless entries a provider can leave behind when it aborts a tool call
// mid-stream. A nameless call cannot be dispatched, so forwarding it would
// only fail later with a confusing error.
func (s *streamState) namedCalls() []ToolCall {
	out := make([]ToolCall, 0, len(s.calls))
	for _, call := range s.calls {
		if strings.TrimSpace(call.Name) == "" {
			continue
		}
		out = append(out, call)
	}
	return out
}

// readEvents reads an event stream and hands data each data payload, in
// place in the reader's buffer, until data says it is done. raw is the body
// read before the first data line: all of it when the provider answered with
// plain JSON instead of a stream.
func readEvents(body io.Reader, data func(payload []byte) (done bool, err error)) (raw []byte, sawData, done bool, err error) {
	reader := readers.Get().(*bufio.Reader)
	reader.Reset(body)
	defer func() {
		reader.Reset(nil)
		readers.Put(reader)
	}()
	var long []byte
	total := 0
	for {
		// A line is read in place; only one longer than the buffer is put
		// together in long.
		line, readErr := reader.ReadSlice('\n')
		total += len(line)
		if total > maxStreamBytes {
			return nil, sawData, false, errStreamTooLarge
		}
		if len(long)+len(line) > maxResponseBytes {
			return nil, sawData, false, ErrResponseTooLarge
		}
		if errors.Is(readErr, bufio.ErrBufferFull) {
			long = append(long, line...)
			continue
		}
		if len(long) > 0 {
			long = append(long, line...)
			line = long
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return raw, sawData, false, fmt.Errorf("llm: read the response: %w", readErr)
		}
		if len(line) > 0 {
			if payload, ok := eventStreamData(bytes.TrimRight(line, "\r\n")); ok {
				sawData = true
				raw = nil
				if done, err := data(payload); done || err != nil {
					return raw, true, done, err
				}
			} else if !sawData {
				if len(raw)+len(line) > maxResponseBytes {
					return nil, false, false, ErrResponseTooLarge
				}
				raw = append(raw, line...)
			}
		}
		long = long[:0]
		if readErr != nil {
			return raw, sawData, false, nil
		}
	}
}

func readEventStream(body io.Reader, onDelta func(Delta)) (ChatResponse, error) {
	state := &streamState{}
	raw, sawData, done, err := readEvents(body, func(payload []byte) (bool, error) {
		if string(payload) == "[DONE]" {
			return true, nil
		}
		return false, state.apply(payload, onDelta)
	})
	switch {
	case err != nil:
		return ChatResponse{}, err
	case done:
		return state.response(), nil
	}
	if !sawData {
		response, err := wire.DecodeResponse(raw)
		if err != nil {
			return ChatResponse{}, err
		}
		emitResponse(response, onDelta)
		return response, nil
	}
	if !state.sawChoice {
		return ChatResponse{}, ErrNoChoices
	}
	// A stream that ends without [DONE] and without a finish_reason was cut
	// short: the text so far is a prefix, not an answer. Reporting the
	// truncation lets the caller retry instead of accepting half a reply.
	if state.finish == "" {
		return ChatResponse{}, fmt.Errorf("%w: no [DONE] and no finish_reason", ErrStreamIncomplete)
	}
	return state.response(), nil
}

// eventStreamData is the data of an event stream line, in place.
func eventStreamData(line []byte) ([]byte, bool) {
	rest, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return nil, false
	}
	return bytes.TrimSpace(rest), true
}

// Usage is the normalized token accounting of one completion. CacheReadTokens
// are prompt tokens the provider served from its prompt cache; they are part
// of PromptTokens for every provider that reports them. ReasoningTokens is the
// share of CompletionTokens the model spent thinking, reported separately so a
// cheap reply that thought hard is still accounted for.
type Usage struct {
	PromptTokens       int64
	CompletionTokens   int64
	TotalTokens        int64
	CacheReadTokens    int64
	CacheWriteTokens   int64
	CacheWrite5mTokens int64
	CacheWrite1hTokens int64
	ReasoningTokens    int64
	ServiceTier        string
}

// usageFields covers every provider spelling of the usage object. The OpenAI
// family nests cache reads under prompt_tokens_details, DeepSeek puts them at
// the top level, and Anthropic names them cache_*_input_tokens.
type usageFields struct {
	PromptTokens             int64  `json:"prompt_tokens"`
	CompletionTokens         int64  `json:"completion_tokens"`
	TotalTokens              int64  `json:"total_tokens"`
	InputTokens              int64  `json:"input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	ReasoningTokens          int64  `json:"reasoning_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
	PromptCacheHitTokens     int64  `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens    int64  `json:"prompt_cache_miss_tokens"`
	CacheWriteTokens         int64  `json:"cache_write_tokens"`
	ServiceTier              string `json:"service_tier"`
	CacheCreation            *struct {
		Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	PromptTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// ParseUsage normalizes a provider usage object. It reports false for an
// absent or empty payload so callers can skip a usage update.
func ParseUsage(raw json.RawMessage) (Usage, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return Usage{}, false
	}
	var fields usageFields
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Usage{}, false
	}
	usage := Usage{
		PromptTokens:     fields.PromptTokens,
		CompletionTokens: fields.CompletionTokens,
		TotalTokens:      fields.TotalTokens,
		CacheWriteTokens: fields.CacheCreationInputTokens,
		ReasoningTokens:  fields.ReasoningTokens,
		ServiceTier:      fields.ServiceTier,
	}
	if fields.CacheCreation != nil {
		usage.CacheWrite5mTokens = fields.CacheCreation.Ephemeral5mInputTokens
		usage.CacheWrite1hTokens = fields.CacheCreation.Ephemeral1hInputTokens
	}
	if usage.CacheWriteTokens == 0 {
		// OpenRouter and a few OpenAI-compatible proxies report the stored
		// prefix as cache_write_tokens rather than Anthropic's spelling.
		usage.CacheWriteTokens = fields.CacheWriteTokens
	}
	if usage.CacheWriteTokens == 0 {
		usage.CacheWriteTokens = usage.CacheWrite5mTokens + usage.CacheWrite1hTokens
	}
	if usage.ReasoningTokens == 0 && fields.CompletionTokensDetails != nil {
		usage.ReasoningTokens = fields.CompletionTokensDetails.ReasoningTokens
	}
	usage.CacheReadTokens = fields.CacheReadInputTokens
	if usage.CacheReadTokens == 0 {
		usage.CacheReadTokens = fields.PromptCacheHitTokens
	}
	if usage.CacheReadTokens == 0 && fields.PromptTokensDetails != nil {
		usage.CacheReadTokens = fields.PromptTokensDetails.CachedTokens
	}
	// Anthropic reports the uncached input, the cache read and the cache
	// write separately, so the prompt size is their sum. DeepSeek's
	// prompt_cache_miss_tokens is deliberately ignored: a miss is not a
	// cache write.
	if fields.PromptTokens == 0 && (fields.InputTokens != 0 || usage.CacheReadTokens != 0 || usage.CacheWriteTokens != 0) {
		usage.PromptTokens = fields.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
	}
	// output_tokens is the only completion count Anthropic and some proxies
	// report; map it whenever the OpenAI field is absent, whether or not a
	// prompt count came along with it.
	if usage.CompletionTokens == 0 {
		usage.CompletionTokens = fields.OutputTokens
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	if usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0 {
		return Usage{}, false
	}
	return usage, true
}
