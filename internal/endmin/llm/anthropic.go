package llm

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// AnthropicMessagesPath is the native Anthropic endpoint. A provider whose
	// base URL points at https://api.anthropic.com/v1 speaks it.
	AnthropicMessagesPath = "/messages"
	anthropicVersion      = "2023-06-01"
	// defaultAnthropicMaxTokens is a documented requirement rather than an
	// optional cap: /messages rejects a request without a positive max_tokens.
	defaultAnthropicMaxTokens = 8192
)

type anthropicRequest struct {
	Model      string             `json:"model"`
	MaxTokens  int                `json:"max_tokens"`
	System     []anthropicBlock   `json:"system,omitempty"`
	Messages   []anthropicMessage `json:"messages"`
	Tools      []anthropicTool    `json:"tools,omitempty"`
	ToolChoice *anthropicChoice   `json:"tool_choice,omitempty"`
	Stream     bool               `json:"stream,omitempty"`
	Thinking   *anthropicThinking `json:"thinking,omitempty"`
}

// anthropicThinking turns on Anthropic's extended thinking. budget_tokens is
// the cap on the reasoning the model may spend before it answers.
type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens"`
}

type anthropicMessage struct {
	Role    string           `json:"role"`
	Content []anthropicBlock `json:"content"`
}

type anthropicBlock struct {
	Type         string            `json:"type"`
	Text         string            `json:"text,omitempty"`
	Thinking     string            `json:"thinking,omitempty"`
	ID           string            `json:"id,omitempty"`
	Name         string            `json:"name,omitempty"`
	Input        json.RawMessage   `json:"input,omitempty"`
	ToolUseID    string            `json:"tool_use_id,omitempty"`
	Content      any               `json:"content,omitempty"`
	IsError      bool              `json:"is_error,omitempty"`
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

type anthropicTool struct {
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	InputSchema  json.RawMessage   `json:"input_schema"`
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

type anthropicChoice struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

// anthropicRequestFrom converts the provider-neutral request into Anthropic's
// /messages shape: system messages move to the top-level system list, and
// tool results become user messages because Anthropic has no tool role.
func anthropicRequestFrom(req ChatRequest, compat providerCompat, stream bool) (anthropicRequest, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicMaxTokens
	}
	out := anthropicRequest{Model: req.Model, MaxTokens: maxTokens, Stream: stream}
	for _, message := range req.Messages {
		if message.Role == "system" {
			if message.Content == "" {
				continue
			}
			out.System = append(out.System, anthropicBlock{Type: "text", Text: message.Content})
		}
	}
	for _, message := range req.Messages {
		switch message.Role {
		case "system":
			continue
		case "assistant":
			blocks := make([]anthropicBlock, 0, 1+len(message.ToolCalls))
			if message.Content != "" {
				blocks = append(blocks, anthropicBlock{Type: "text", Text: message.Content})
			}
			for _, call := range message.ToolCalls {
				blocks = append(blocks, anthropicBlock{
					Type:  "tool_use",
					ID:    call.ID,
					Name:  call.Name,
					Input: anthropicToolInput(call.Arguments),
				})
			}
			if len(blocks) == 0 {
				continue
			}
			out.appendAssistantBlocks(blocks)
		case "tool":
			content := message.Content
			if content == "" {
				content = "(no output)"
			}
			block := anthropicBlock{Type: "tool_result", ToolUseID: message.ToolCallID, Content: content}
			out.appendUserBlock(block)
		default:
			if message.Content == "" {
				continue
			}
			out.appendUserBlock(anthropicBlock{Type: "text", Text: message.Content})
		}
	}
	for _, tool := range req.Tools {
		schema := tool.Parameters
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out.Tools = append(out.Tools, anthropicTool{Name: tool.Name, Description: tool.Description, InputSchema: schema})
	}
	if req.ToolChoice != nil {
		if choice := anthropicChoiceFrom(*req.ToolChoice); choice != nil {
			out.ToolChoice = choice
		}
	}
	if budget := anthropicThinkingBudget(req.ReasoningEffort); budget > 0 {
		// Anthropic requires max_tokens to exceed budget_tokens: the answer
		// gets whatever room is left after the reasoning spent its budget.
		if out.MaxTokens <= budget {
			out.MaxTokens = budget + 1024
		}
		out.Thinking = &anthropicThinking{Type: "enabled", BudgetTokens: budget}
	}
	if compat.supportsAnthropicCache {
		switch retention := cacheRetention(req.CacheRetention); retention {
		case "none":
		default:
			control := &wireCacheControl{Type: "ephemeral"}
			if retention == "long" {
				control.TTL = "1h"
			}
			// At most four breakpoints are allowed. Anchoring the system
			// prompt, the tool list and the newest user turn covers the
			// stable prefix plus everything the model just read. A tool_result
			// block is never a breakpoint: its content changes on every call,
			// so a marker there never hits the cache.
			marked := 0
			if len(out.System) > 0 && marked < maxCacheBreakpoints {
				out.System[len(out.System)-1].CacheControl = control
				marked++
			}
			if len(out.Tools) > 0 && marked < maxCacheBreakpoints {
				out.Tools[len(out.Tools)-1].CacheControl = control
				marked++
			}
			if i, j := out.lastCacheableUserBlock(); i >= 0 && marked < maxCacheBreakpoints {
				out.Messages[i].Content[j].CacheControl = control
			}
		}
	}
	return out, nil
}

// anthropicThinkingBudget maps the provider-neutral reasoning effort onto
// Anthropic's thinking budget in tokens. Zero means thinking stays off.
func anthropicThinkingBudget(effort string) int {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low", "minimal":
		return 2048
	case "medium":
		return 4096
	case "high":
		return 8192
	case "xhigh", "max":
		return 16384
	default:
		return 0
	}
}

// appendUserBlock adds a block to the newest user turn, coalescing consecutive
// user-role messages because Anthropic requires alternating roles.
func (r *anthropicRequest) appendUserBlock(block anthropicBlock) {
	if n := len(r.Messages); n > 0 && r.Messages[n-1].Role == "user" {
		r.Messages[n-1].Content = append(r.Messages[n-1].Content, block)
		return
	}
	r.Messages = append(r.Messages, anthropicMessage{Role: "user", Content: []anthropicBlock{block}})
}

// appendAssistantBlocks adds a whole assistant turn. Consecutive assistant
// messages are coalesced symmetrically to appendUserBlock: Anthropic rejects a
// transcript whose roles do not alternate, and a client that splits one
// assistant reply across two messages must still produce a valid request.
func (r *anthropicRequest) appendAssistantBlocks(blocks []anthropicBlock) {
	if len(blocks) == 0 {
		return
	}
	if n := len(r.Messages); n > 0 && r.Messages[n-1].Role == "assistant" {
		r.Messages[n-1].Content = append(r.Messages[n-1].Content, blocks...)
		return
	}
	r.Messages = append(r.Messages, anthropicMessage{Role: "assistant", Content: blocks})
}

// lastCacheableUserBlock finds the newest user block that is not a tool
// result. A tool_result arrives on every call, so a cache breakpoint on it
// would never match; the last plain user turn is the real stable boundary.
func (r anthropicRequest) lastCacheableUserBlock() (msg, block int) {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role != "user" {
			continue
		}
		content := r.Messages[i].Content
		for j := len(content) - 1; j >= 0; j-- {
			if content[j].Type != "tool_result" {
				return i, j
			}
		}
	}
	return -1, -1
}

func anthropicToolInput(arguments string) json.RawMessage {
	trimmed := strings.TrimSpace(arguments)
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return json.RawMessage(`{}`)
	}
	if trimmed[0] != '{' {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(trimmed)
}

func anthropicChoiceFrom(choice ToolChoice) *anthropicChoice {
	switch choice.Type {
	case "function", "tool", "any":
		// Both "function" and "tool" carry an optional name; only a non-empty
		// name forces a specific tool, otherwise any tool is allowed.
		if (choice.Type == "function" || choice.Type == "tool") && choice.Name != "" {
			return &anthropicChoice{Type: "tool", Name: choice.Name}
		}
		return &anthropicChoice{Type: "any"}
	case "none":
		return &anthropicChoice{Type: "none"}
	case "", "auto":
		return &anthropicChoice{Type: "auto"}
	}
	return &anthropicChoice{Type: "auto"}
}

type anthropicResponse struct {
	Content []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Input    json.RawMessage `json:"input"`
	} `json:"content"`
	StopReason string          `json:"stop_reason"`
	Usage      json.RawMessage `json:"usage"`
	Error      *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// decodeAnthropicResponse decodes one /messages payload. Usage is preserved
// verbatim so ParseUsage can normalize Anthropic's input/cache split.
func decodeAnthropicResponse(data []byte) (ChatResponse, error) {
	var payload anthropicResponse
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&payload); err != nil {
		return ChatResponse{}, fmt.Errorf("llm: decode the response: %w", err)
	}
	if payload.Error != nil && payload.Error.Message != "" {
		return ChatResponse{}, fmt.Errorf("%w: %s", ErrProviderError, payload.Error.Message)
	}
	if len(payload.Content) == 0 && payload.StopReason == "" {
		return ChatResponse{}, ErrNoChoices
	}
	out := ChatResponse{FinishReason: anthropicStopReason(payload.StopReason), Usage: payload.Usage}
	var text, reasoning []byte
	for _, block := range payload.Content {
		switch block.Type {
		case "text":
			text = append(text, block.Text...)
		case "thinking":
			reasoning = append(reasoning, block.Thinking...)
		case "tool_use":
			arguments := "{}"
			if trimmed := bytes.TrimSpace(block.Input); len(trimmed) > 0 {
				arguments = string(trimmed)
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: block.ID, Name: block.Name, Arguments: arguments})
		}
	}
	out.Content = string(text)
	out.Reasoning = string(reasoning)
	return out, nil
}

func anthropicStopReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	case "":
		return ""
	}
	return reason
}

type anthropicStreamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		StopReason string          `json:"stop_reason"`
		Usage      json.RawMessage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Input    json.RawMessage `json:"input"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage json.RawMessage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type anthropicStreamState struct {
	content   []byte
	reasoning []byte
	blocks    map[int]*anthropicStreamBlock
	order     []int
	finish    string
	// usage merges message_start.message.usage with message_delta.usage: the
	// prompt and cache counts arrive first, the output count last.
	usage   map[string]json.RawMessage
	started bool
	// stopped records that message_stop arrived, the terminal marker of
	// Anthropic's framing.
	stopped bool
}

type anthropicStreamBlock struct {
	kind      string
	id        string
	name      string
	arguments []byte
	input     json.RawMessage
}

func (s *anthropicStreamState) call(index int) *anthropicStreamBlock {
	if s.blocks == nil {
		s.blocks = make(map[int]*anthropicStreamBlock)
	}
	block, ok := s.blocks[index]
	if !ok {
		block = &anthropicStreamBlock{}
		s.blocks[index] = block
		s.order = append(s.order, index)
	}
	return block
}

func (s *anthropicStreamState) mergeUsage(raw json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return
	}
	if s.usage == nil {
		s.usage = make(map[string]json.RawMessage, len(fields))
	}
	// message_delta repeats the prompt counts as nulls or zeros; skipping the
	// nulls and the repeated zeros is what makes the merge cumulative.
	mergeUsageFields(s.usage, fields)
}

func (s *anthropicStreamState) response() ChatResponse {
	out := ChatResponse{Content: string(s.content), Reasoning: string(s.reasoning), FinishReason: anthropicStopReason(s.finish)}
	if len(s.usage) > 0 {
		if data, err := json.Marshal(s.usage); err == nil {
			out.Usage = data
		}
	}
	for _, index := range s.order {
		block := s.blocks[index]
		if block.kind != "tool_use" && block.id == "" && block.name == "" {
			continue
		}
		var arguments string
		switch {
		case len(block.arguments) > 0:
			arguments = string(block.arguments)
		case len(bytes.TrimSpace(block.input)) > 0:
			arguments = string(bytes.TrimSpace(block.input))
		default:
			arguments = "{}"
		}
		if !json.Valid([]byte(arguments)) {
			arguments = "{}"
		}
		out.ToolCalls = append(out.ToolCalls, ToolCall{ID: block.id, Name: block.name, Arguments: arguments})
	}
	return out
}

func (s *anthropicStreamState) apply(payload []byte, onDelta func(Delta)) error {
	var event anthropicStreamEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return fmt.Errorf("llm: decode the response: %w", err)
	}
	if event.Type == "error" {
		message := "the provider reported an error"
		if event.Error != nil && event.Error.Message != "" {
			message = event.Error.Message
		}
		return fmt.Errorf("%w: %s", ErrProviderError, message)
	}
	switch event.Type {
	case "message_start":
		s.started = true
		if event.Message != nil {
			s.mergeUsage(event.Message.Usage)
			if event.Message.StopReason != "" {
				s.finish = event.Message.StopReason
			}
		}
	case "content_block_start":
		s.started = true
		block := s.call(event.Index)
		if event.ContentBlock != nil {
			block.kind = event.ContentBlock.Type
			block.id = event.ContentBlock.ID
			block.name = event.ContentBlock.Name
			if len(bytes.TrimSpace(event.ContentBlock.Input)) > 0 {
				block.input = append(json.RawMessage(nil), event.ContentBlock.Input...)
			}
			if text := event.ContentBlock.Text; text != "" {
				s.content = append(s.content, text...)
				onDelta(Delta{Content: text})
			}
			if thinking := event.ContentBlock.Thinking; thinking != "" {
				s.reasoning = append(s.reasoning, thinking...)
				onDelta(Delta{Reasoning: thinking})
			}
		}
	case "content_block_delta":
		s.started = true
		if event.Delta == nil {
			return nil
		}
		switch event.Delta.Type {
		case "thinking_delta":
			if event.Delta.Thinking != "" {
				s.reasoning = append(s.reasoning, event.Delta.Thinking...)
				onDelta(Delta{Reasoning: event.Delta.Thinking})
			}
		case "input_json_delta":
			if event.Delta.PartialJSON != "" {
				call := s.call(event.Index)
				call.arguments = append(call.arguments, event.Delta.PartialJSON...)
			}
		default:
			if event.Delta.Text != "" {
				s.content = append(s.content, event.Delta.Text...)
				onDelta(Delta{Content: event.Delta.Text})
			}
		}
	case "message_delta":
		if event.Delta != nil && event.Delta.StopReason != "" {
			s.finish = event.Delta.StopReason
		}
		s.mergeUsage(event.Usage)
	case "message_stop":
		s.started = true
		s.stopped = true
	}
	return nil
}

// readAnthropicEventStream reads Anthropic's SSE framing, which carries the
// event name on its own line and the payload on the data line.
func readAnthropicEventStream(body io.Reader, onDelta func(Delta)) (ChatResponse, error) {
	reader := bufio.NewReaderSize(body, 64<<10)
	state := &anthropicStreamState{}
	total := 0
	sawData := false
	var raw []byte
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
					// Anthropic closes a stream with message_stop, not
					// [DONE]; accept it as a terminator only once the
					// message really finished.
					if state.stopped {
						return state.response(), nil
					}
					continue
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
		response, err := decodeAnthropicResponse(raw)
		if err != nil {
			return ChatResponse{}, err
		}
		emitResponse(response, onDelta)
		return response, nil
	}
	if !state.started && state.finish == "" && len(state.content) == 0 && len(state.order) == 0 {
		return ChatResponse{}, ErrNoChoices
	}
	// message_stop is the only terminal marker in Anthropic's framing, so a
	// stream that ends without it was cut short.
	if !state.stopped {
		return ChatResponse{}, fmt.Errorf("%w: no message_stop", ErrStreamIncomplete)
	}
	return state.response(), nil
}
