package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const eventStreamAccept = "text/event-stream, application/json"

type wireStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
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
	} `json:"error"`
}

func (c *Client) Stream(ctx context.Context, req ChatRequest, onDelta func(Delta)) (ChatResponse, error) {
	if onDelta == nil {
		onDelta = func(Delta) {}
	}
	endpoint, key, body, doer, err := c.prepare(ctx, req, true)
	if err != nil {
		return ChatResponse{}, err
	}
	var last error
	for attempt := 0; ; attempt++ {
		response, retry, delay, err := c.streamAttempt(ctx, doer, endpoint, key, body, onDelta)
		if err == nil {
			return response, nil
		}
		last = err
		if !retry || attempt >= maxRetries {
			return ChatResponse{}, last
		}
		if delay <= 0 {
			delay = backoff(attempt)
		}
		if err := c.wait(ctx, delay); err != nil {
			return ChatResponse{}, errors.Join(last, err)
		}
	}
}

func (c *Client) streamAttempt(ctx context.Context, doer Doer, endpoint, key string, body []byte, onDelta func(Delta)) (ChatResponse, bool, time.Duration, error) {
	req, cancel, err := newAttemptRequest(ctx, endpoint, key, body, eventStreamAccept)
	if err != nil {
		return ChatResponse{}, false, 0, err
	}
	defer cancel()
	resp, err := doer.Do(req)
	if err != nil {
		return ChatResponse{}, false, 0, fmt.Errorf("llm: send the request: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		closeErr := resp.Body.Close()
		if readErr != nil {
			return ChatResponse{}, false, 0, fmt.Errorf("llm: read the response: %w", readErr)
		}
		if closeErr != nil {
			return ChatResponse{}, false, 0, fmt.Errorf("llm: close the response: %w", closeErr)
		}
		retry, delay, err := statusError(resp, data)
		return ChatResponse{}, retry, delay, err
	}
	if !isEventStream(resp.Header.Get("Content-Type")) {
		data, readErr := readLimited(resp.Body)
		if err := closeStreamBody(resp.Body, readErr); err != nil {
			return ChatResponse{}, false, 0, err
		}
		response, err := decodeResponse(data)
		if err != nil {
			return ChatResponse{}, false, 0, err
		}
		emitResponse(response, onDelta)
		return response, false, 0, nil
	}
	response, readErr := readEventStream(resp.Body, onDelta)
	if err := closeStreamBody(resp.Body, readErr); err != nil {
		return ChatResponse{}, false, 0, err
	}
	return response, false, 0, nil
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

type streamState struct {
	content   []byte
	reasoning []byte
	calls     []ToolCall
	finish    string
	usage     json.RawMessage
	sawChoice bool
}

func (s *streamState) response() ChatResponse {
	return ChatResponse{
		Content:      string(s.content),
		Reasoning:    string(s.reasoning),
		ToolCalls:    s.calls,
		FinishReason: s.finish,
		Usage:        s.usage,
	}
}

func (s *streamState) apply(payload []byte, onDelta func(Delta)) error {
	var chunk wireStreamChunk
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return fmt.Errorf("llm: decode the response: %w", err)
	}
	if chunk.Error != nil && chunk.Error.Message != "" {
		return fmt.Errorf("%w: %s", ErrProviderError, chunk.Error.Message)
	}
	if usage := bytes.TrimSpace(chunk.Usage); len(usage) > 0 && !bytes.Equal(usage, []byte("null")) {
		s.usage = append(json.RawMessage(nil), usage...)
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	s.sawChoice = true
	choice := chunk.Choices[0]
	if choice.FinishReason != "" {
		s.finish = choice.FinishReason
	}
	s.mergeCalls(choice.Delta.ToolCalls)
	reasoning := choice.Delta.Reasoning
	if reasoning == "" {
		reasoning = choice.Delta.ReasoningContent
	}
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

func (s *streamState) mergeCalls(deltas []wireToolCallDelta) {
	for _, delta := range deltas {
		if delta.Index < 0 {
			continue
		}
		for len(s.calls) <= delta.Index {
			s.calls = append(s.calls, ToolCall{})
		}
		call := &s.calls[delta.Index]
		if delta.ID != "" {
			call.ID = delta.ID
		}
		if delta.Function.Name != "" {
			call.Name = delta.Function.Name
		}
		call.Arguments += delta.Function.Arguments
	}
}

func readEventStream(body io.Reader, onDelta func(Delta)) (ChatResponse, error) {
	reader := bufio.NewReaderSize(body, 64<<10)
	state := &streamState{}
	var raw []byte
	total := 0
	sawData := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return ChatResponse{}, fmt.Errorf("llm: read the response: %w", err)
		}
		if line != "" {
			total += len(line)
			if total > maxResponseBytes {
				return ChatResponse{}, ErrResponseTooLarge
			}
			if !sawData {
				raw = append(raw, line...)
			}
			text := strings.TrimRight(line, "\r\n")
			if payload, ok := eventStreamPayload(text); ok {
				sawData = true
				if payload == "[DONE]" {
					return state.response(), nil
				}
				if err := state.apply([]byte(payload), onDelta); err != nil {
					return ChatResponse{}, err
				}
			}
		}
		if err != nil {
			break
		}
	}
	if !sawData {
		response, err := decodeResponse(raw)
		if err != nil {
			return ChatResponse{}, err
		}
		emitResponse(response, onDelta)
		return response, nil
	}
	if !state.sawChoice {
		return ChatResponse{}, ErrNoChoices
	}
	return state.response(), nil
}

func eventStreamPayload(line string) (string, bool) {
	if !strings.HasPrefix(line, "data:") {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(line, "data:")), true
}
