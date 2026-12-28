package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/wire"
)

const (
	// AnthropicMessagesPath is the native Anthropic endpoint. A provider whose
	// base URL points at https://api.anthropic.com/v1 speaks it.
	AnthropicMessagesPath = "/messages"
	anthropicVersion      = "2023-06-01"
	// defaultAnthropicMaxTokens is a documented requirement rather than an
	// optional cap: /messages rejects a request without a positive max_tokens.
	// A streamed request asks for the model's own ceiling instead, so a long
	// reply is never cut off by a limit of ours.
	defaultAnthropicMaxTokens = 8192
	anthropicBlockText        = "text"
	anthropicFormatPrompt     = "Answer with only one JSON object of this schema, without code fences:\n"
)

type anthropicRequest struct {
	Model        string             `json:"model"`
	MaxTokens    int                `json:"max_tokens"`
	System       []anthropicBlock   `json:"system,omitempty"`
	Messages     []anthropicMessage `json:"messages"`
	Tools        []anthropicTool    `json:"tools,omitempty"`
	ToolChoice   *anthropicChoice   `json:"tool_choice,omitempty"`
	Stream       bool               `json:"stream,omitempty"`
	Thinking     *anthropicThinking `json:"thinking,omitempty"`
	OutputConfig *anthropicOutput   `json:"output_config,omitempty"`
}

// anthropicThinking turns on Anthropic's extended thinking. budget_tokens is
// the cap on the reasoning the model may spend before it answers.
type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type anthropicMessage struct {
	Role    string           `json:"role"`
	Content []anthropicBlock `json:"content"`
}

type anthropicBlock struct {
	Type         string             `json:"type"`
	Text         string             `json:"text,omitempty"`
	Thinking     string             `json:"thinking,omitempty"`
	ID           string             `json:"id,omitempty"`
	Name         string             `json:"name,omitempty"`
	Input        json.RawMessage    `json:"input,omitempty"`
	ToolUseID    string             `json:"tool_use_id,omitempty"`
	Content      any                `json:"content,omitempty"`
	IsError      bool               `json:"is_error,omitempty"`
	CacheControl *wire.CacheControl `json:"cache_control,omitempty"`
	Source       *anthropicSource   `json:"source,omitempty"`
}

func applyFormat(c providerCompat, out *anthropicRequest, format *ResponseFormat) {
	if format == nil || format.Type != "json_schema" || len(bytes.TrimSpace(format.Schema)) == 0 {
		return
	}
	if c.AnthropicFirstParty {
		outputConfigOf(out).Format = &anthropicFormat{Type: format.Type, Schema: format.Schema}
		return
	}
	out.System = append(out.System, anthropicBlock{Type: anthropicBlockText, Text: anthropicFormatPrompt + string(format.Schema)})
}

func outputConfigOf(out *anthropicRequest) *anthropicOutput {
	if out.OutputConfig == nil {
		out.OutputConfig = &anthropicOutput{}
	}
	return out.OutputConfig
}

// anthropicSource is the data of an image block.
type anthropicSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

func anthropicImages(images []Image) []anthropicBlock {
	blocks := make([]anthropicBlock, 0, len(images))
	for _, img := range images {
		blocks = append(blocks, anthropicBlock{Type: "image", Source: &anthropicSource{Type: "base64", MediaType: img.MediaType, Data: img.Base64()}})
	}
	return blocks
}

type anthropicTool struct {
	Name         string             `json:"name"`
	Description  string             `json:"description,omitempty"`
	InputSchema  json.RawMessage    `json:"input_schema"`
	CacheControl *wire.CacheControl `json:"cache_control,omitempty"`
}

type anthropicChoice struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

// anthropicCeiling is the most a model may write in one reply. Only a stream
// asks for it: Anthropic refuses an unstreamed request that could run that long.
func anthropicCeiling(provider, model string, stream bool) int {
	if stream {
		if m, ok := modelsdev.Default().Model(provider, model); ok && m.Output > 0 {
			return m.Output
		}
	}
	return defaultAnthropicMaxTokens
}

// anthropicRequestFrom converts the provider-neutral request into Anthropic's
// /messages shape: system messages move to the top-level system list, and
// tool results become user messages because Anthropic has no tool role.
func anthropicRequestFrom(req ChatRequest, compat providerCompat, stream bool, oauthVersion string) (anthropicRequest, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = anthropicCeiling(req.Provider, req.Model, stream)
	}
	out := anthropicRequest{Model: req.Model, MaxTokens: maxTokens, Stream: stream}
	for _, message := range req.Messages {
		if message.Role == "system" {
			if message.Content == "" {
				continue
			}
			out.System = append(out.System, anthropicBlock{Type: anthropicBlockText, Text: message.Content})
		}
	}
	for _, message := range req.Messages {
		switch message.Role {
		case "system":
			continue
		case "assistant":
			blocks := make([]anthropicBlock, 0, 1+len(message.ToolCalls))
			if message.Content != "" {
				blocks = append(blocks, anthropicBlock{Type: anthropicBlockText, Text: message.Content})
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
			if len(message.Images) > 0 {
				block.Content = append([]anthropicBlock{{Type: anthropicBlockText, Text: content}}, anthropicImages(message.Images)...)
			}
			out.appendUserBlock(block)
		default:
			for _, image := range anthropicImages(message.Images) {
				out.appendUserBlock(image)
			}
			if message.Content == "" {
				continue
			}
			out.appendUserBlock(anthropicBlock{Type: anthropicBlockText, Text: message.Content})
		}
	}
	for _, tool := range req.Tools {
		schema := tool.Parameters
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out.Tools = append(out.Tools, anthropicTool{Name: tool.Name, Description: tool.Description.String(), InputSchema: schema})
	}
	if req.ToolChoice != nil {
		if choice := anthropicChoiceFrom(*req.ToolChoice); choice != nil {
			out.ToolChoice = choice
		}
	}
	if budget := anthropicThinkingBudget(req.ReasoningEffort); budget > 0 {
		// Anthropic requires max_tokens to exceed budget_tokens: the answer
		// gets whatever room is left after the reasoning spent its budget.
		out.MaxTokens = withThinkingRoom(out.MaxTokens, budget)
		out.Thinking = &anthropicThinking{Type: "enabled", BudgetTokens: budget}
	}
	req.least.applyAnthropic(&out)
	applyFormat(compat, &out, req.ResponseFormat)
	if compat.SupportsAnthropicCache {
		switch retention := wire.CacheRetention(req.CacheRetention); retention {
		case "none":
		default:
			control := &wire.CacheControl{Type: "ephemeral"}
			if retention == "long" {
				control.TTL = "1h"
			}
			// The prompt renders tools, then system, then messages, so one
			// marker on the last system block caches the tool list too; the
			// tool list takes the marker only when there is no system prompt.
			// The conversation tail takes two more: the last block of this
			// request, which writes the entry the next turn reads, and the last
			// block of the previous user turn, which is where the previous
			// request wrote its entry. That second anchor is a guaranteed read
			// point even when one turn appends more blocks than the 20-block
			// lookback reaches. Both are usually tool_result blocks in a tool
			// loop, and that is fine: an entry is keyed by the prefix up to the
			// marker, and the next request repeats that prefix unchanged.
			switch {
			case len(out.System) > 0:
				out.System[len(out.System)-1].CacheControl = control
			case len(out.Tools) > 0:
				out.Tools[len(out.Tools)-1].CacheControl = control
			}
			for _, anchor := range out.cacheAnchors() {
				out.Messages[anchor[0]].Content[anchor[1]].CacheControl = control
			}
		}
	}
	if oauthVersion != "" {
		// OAuth requests must carry Claude Code's billing header and identity
		// prompt ahead of the real system prompt, uncached so the marker stays
		// on the block the caller rendered.
		var injected []anthropicBlock
		if header := anthropic.BillingHeader(oauthVersion, firstUserText(req.Messages)); header != "" {
			injected = append(injected, anthropicBlock{Type: anthropicBlockText, Text: header})
		}
		injected = append(injected, anthropicBlock{Type: anthropicBlockText, Text: anthropic.IdentityPrompt})
		out.System = append(injected, out.System...)
	}
	return out, nil
}

// firstUserText is the content of the first user message, which seeds the
// OAuth billing header.
func firstUserText(messages []Message) string {
	for _, message := range messages {
		if message.Role == "user" {
			return message.Content
		}
	}
	return ""
}

func withThinkingRoom(limit, budget int) int {
	if limit <= budget {
		return budget + 1024
	}
	return limit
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

// cacheAnchors returns the message and block indexes of the conversation-tail
// cache breakpoints: the last markable block of the newest message, then the
// last markable block of the user turn before the newest assistant turn. The
// second is omitted when it does not exist or is the same block.
func (r anthropicRequest) cacheAnchors() [][2]int {
	anchors := make([][2]int, 0, 2)
	last := len(r.Messages) - 1
	if last < 0 {
		return anchors
	}
	if block := lastMarkableBlock(r.Messages[last].Content); block >= 0 {
		anchors = append(anchors, [2]int{last, block})
	}
	assistant := -1
	for i := last; i >= 0; i-- {
		if r.Messages[i].Role == "assistant" {
			assistant = i
			break
		}
	}
	for i := assistant - 1; i >= 0; i-- {
		if r.Messages[i].Role != "user" {
			continue
		}
		if block := lastMarkableBlock(r.Messages[i].Content); block >= 0 {
			anchors = append(anchors, [2]int{i, block})
		}
		break
	}
	return anchors
}

// lastMarkableBlock returns the index of the newest block that may carry
// cache_control. Thinking blocks cannot, so the search walks back past them.
func lastMarkableBlock(content []anthropicBlock) int {
	for j := len(content) - 1; j >= 0; j-- {
		switch content[j].Type {
		case "thinking", "redacted_thinking":
			continue
		}
		return j
	}
	return -1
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
	Delta struct {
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
	// Decode into one event per stream, including the inline token delta.
	event       anthropicStreamEvent
	outputBytes int
	content     []byte
	reasoning   []byte
	blocks      map[int]*anthropicStreamBlock
	order       []int
	finish      string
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

func (s *anthropicStreamState) response() ChatResponse {
	// Handed over: the state is not used after it.
	out := ChatResponse{Content: borrow.Own(s.content), Reasoning: borrow.Own(s.reasoning), FinishReason: anthropicStopReason(s.finish)}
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
			arguments = borrow.Own(block.arguments)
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
	s.event = anthropicStreamEvent{}
	event := &s.event
	if err := base.Unmarshal(payload, event); err != nil {
		return fmt.Errorf("llm: decode the response: %w", err)
	}
	if event.Type == "error" {
		message := "the provider reported an error"
		if event.Error != nil && event.Error.Message != "" {
			message = event.Error.Message
		}
		return fmt.Errorf("%w: %s", ErrProviderError, message)
	}
	if b := event.ContentBlock; b != nil {
		s.outputBytes += len(b.ID) + len(b.Name) + len(b.Text) + len(b.Thinking) + len(b.Input)
	}
	s.outputBytes += len(event.Delta.Text) + len(event.Delta.Thinking) + len(event.Delta.PartialJSON)
	if s.outputBytes > maxResponseBytes {
		return ErrResponseTooLarge
	}
	switch event.Type {
	case "message_start":
		s.started = true
		if event.Message != nil {
			accumulateUsage(&s.usage, event.Message.Usage)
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
		if event.Delta.StopReason != "" {
			s.finish = event.Delta.StopReason
		}
		accumulateUsage(&s.usage, event.Usage)
	case "message_stop":
		s.started = true
		s.stopped = true
	}
	return nil
}

// readAnthropicEventStream reads Anthropic's SSE framing, which carries the
// event name on its own line and the payload on the data line.
func readAnthropicEventStream(body io.Reader, onDelta func(Delta)) (ChatResponse, error) {
	state := &anthropicStreamState{}
	raw, sawData, done, err := readEvents(body, func(payload []byte) (bool, error) {
		if string(payload) == "[DONE]" {
			// Anthropic closes a stream with message_stop, not [DONE];
			// accept it as a terminator only once the message really
			// finished.
			return state.stopped, nil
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
