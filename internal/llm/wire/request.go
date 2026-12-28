package wire

import "encoding/json"

type requestMessage struct {
	Role       string            `json:"role"`
	Content    any               `json:"content"`
	ToolCalls  []requestToolCall `json:"tool_calls,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	Name       string            `json:"name,omitempty"`
	// ReasoningContent is sent, even empty, on every assistant message to a
	// provider that wants its thinking back.
	ReasoningContent *string `json:"reasoning_content,omitempty"`
}

// contentPart is the content-part form OpenRouter accepts cache_control
// markers on.
type contentPart struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`
}

// imagePart is an image in the OpenAI content-part form.
type imagePart struct {
	Type     string `json:"type"`
	ImageURL struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

// imageParts is text and images as content parts, the text first.
func imageParts(text string, images []Image) []any {
	parts := []any{contentPart{Type: "text", Text: text}}
	for _, img := range images {
		part := imagePart{Type: "image_url"}
		part.ImageURL.URL = img.DataURL()
		parts = append(parts, part)
	}
	return parts
}

type CacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type requestToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type"`
	Function functionCall `json:"function"`
}

type functionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

type requestTool struct {
	Type     string       `json:"type"`
	Function functionSpec `json:"function"`
}

type functionSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type responseFormat struct {
	Type       string      `json:"type"`
	JSONSchema *jsonSchema `json:"json_schema,omitempty"`
}

type jsonSchema struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Strict bool            `json:"strict,omitempty"`
}

type Request struct {
	Model                string           `json:"model"`
	Messages             []requestMessage `json:"messages"`
	Tools                []requestTool    `json:"tools,omitempty"`
	ToolChoice           any              `json:"tool_choice,omitempty"`
	ResponseFormat       *responseFormat  `json:"response_format,omitempty"`
	MaxTokens            int              `json:"max_tokens,omitempty"`
	MaxCompletionTokens  int              `json:"max_completion_tokens,omitempty"`
	ReasoningEffort      string           `json:"reasoning_effort,omitempty"`
	Reasoning            *Reasoning       `json:"reasoning,omitempty"`
	Thinking             *Thinking        `json:"thinking,omitempty"`
	PromptCacheKey       string           `json:"prompt_cache_key,omitempty"`
	PromptCacheRetention string           `json:"prompt_cache_retention,omitempty"`
	CacheControl         *CacheControl    `json:"cache_control,omitempty"`
	Stream               bool             `json:"stream,omitempty"`
	StreamOptions        *StreamOptions   `json:"stream_options,omitempty"`
}

// Thinking is the switch of providers that have one for thinking.
type Thinking struct {
	Type string `json:"type"`
}

// Reasoning is how OpenRouter takes an effort.
type Reasoning struct {
	Effort string `json:"effort"`
}

type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// maxCacheBreakpoints is Anthropic's documented limit on cache_control
// breakpoints per request; OpenRouter applies the same rule to its content
// parts.
const maxCacheBreakpoints = 4

type RequestInput struct {
	Model           string
	Messages        []Message
	Tools           []ToolSpec
	ToolChoice      *ToolChoice
	ResponseFormat  *ResponseFormat
	MaxTokens       int
	ReasoningEffort string
	CacheRetention  string
	CacheKey        string
}

func BuildRequest(req RequestInput, compat Compat) Request {
	out := Request{Model: req.Model}
	if len(req.Messages) > 0 {
		out.Messages = make([]requestMessage, 0, len(req.Messages))
	}
	if len(req.Tools) > 0 {
		out.Tools = make([]requestTool, 0, len(req.Tools))
	}
	// reasoning_effort is an OpenAI-family field: a custom or third-party
	// endpoint that does not document it rejects the whole request.
	if compat.SupportsReasoningEffort {
		out.ReasoningEffort = req.ReasoningEffort
	}
	if req.MaxTokens > 0 {
		if compat.UseMaxCompletionTokens {
			out.MaxCompletionTokens = req.MaxTokens
		} else {
			out.MaxTokens = req.MaxTokens
		}
	}
	retention := CacheRetention(req.CacheRetention)
	if retention != "none" && compat.SupportsPromptCacheKey && req.CacheKey != "" {
		out.PromptCacheKey = req.CacheKey
	}
	if retention == "long" && compat.SupportsPromptCacheRetention {
		out.PromptCacheRetention = "24h"
	}
	marker := cacheMarker{enabled: compat.SupportsCacheControl && retention != "none", retention: retention}
	// The system prompt always takes an explicit marker, so the expensive
	// shared prefix has a read point whatever happens later in the messages.
	// Where the endpoint documents top-level automatic caching, that field
	// caches the growing tail: it moves the breakpoint onto the last cacheable
	// block every turn, tool results included, so each turn of a tool loop
	// reads the previous one. Elsewhere the newest non-tool user turn takes the
	// second marker, because an arbitrary endpoint may reject content parts on
	// a tool message.
	automatic := marker.enabled && compat.SupportsAutomaticCache
	if automatic {
		out.CacheControl = marker.control()
	}
	lastSystem := -1
	lastUser := -1
	if marker.enabled {
		for i, message := range req.Messages {
			switch message.Role {
			case "system":
				if message.Content != "" {
					lastSystem = i
				}
			case "user":
				if message.Content != "" && !automatic {
					lastUser = i
				}
			}
		}
	}
	marked := 0
	// Tool messages cannot carry images in this dialect: the images of a run
	// of tool results follow it in one user message.
	var pending []Image
	flush := func() {
		if len(pending) > 0 {
			out.Messages = append(out.Messages, requestMessage{Role: "user", Content: imageParts("The images the tool calls above returned:", pending)})
			pending = nil
		}
	}
	for i, message := range req.Messages {
		if message.Role != "tool" {
			flush()
		}
		turn := requestMessage{
			Role:       message.Role,
			Content:    message.Content,
			ToolCallID: message.ToolCallID,
			Name:       message.Name,
		}
		if compat.ReturnsReasoning && message.Role == "assistant" {
			turn.ReasoningContent = &req.Messages[i].Reasoning
		}
		if len(message.ToolCalls) > 0 {
			turn.ToolCalls = make([]requestToolCall, 0, len(message.ToolCalls))
		}
		for _, call := range message.ToolCalls {
			turn.ToolCalls = append(turn.ToolCalls, requestToolCall{
				ID:       call.ID,
				Type:     "function",
				Function: functionCall{Name: call.Name, Arguments: call.Arguments},
			})
		}
		boundary := marker.enabled && message.Role != "tool" && marked < maxCacheBreakpoints && (i == lastSystem || i == lastUser)
		switch {
		case len(message.Images) > 0 && message.Role == "tool":
			pending = append(pending, message.Images...)
		case len(message.Images) > 0:
			parts := imageParts(message.Content, message.Images)
			if boundary {
				parts[0] = contentPart{Type: "text", Text: message.Content, CacheControl: marker.control()}
				marked++
			}
			turn.Content = parts
		case boundary:
			turn.Content = []contentPart{{
				Type:         "text",
				Text:         message.Content,
				CacheControl: marker.control(),
			}}
			marked++
		}
		out.Messages = append(out.Messages, turn)
	}
	flush()
	for _, tool := range req.Tools {
		out.Tools = append(out.Tools, requestTool{
			Type:     "function",
			Function: functionSpec{Name: tool.Name, Description: tool.Description.String(), Parameters: tool.Parameters},
		})
	}
	if req.ToolChoice != nil {
		out.ToolChoice = toolChoice(*req.ToolChoice)
	}
	if req.ResponseFormat != nil {
		out.ResponseFormat = formatOf(*req.ResponseFormat)
	}
	return out
}

// cacheMarker encodes the provider cache_control marker for one request.
type cacheMarker struct {
	enabled   bool
	retention string
}

func (m cacheMarker) control() *CacheControl {
	control := &CacheControl{Type: "ephemeral"}
	if m.retention == "long" {
		control.TTL = "1h"
	}
	return control
}

func toolChoice(choice ToolChoice) any {
	if choice.Type == "function" && choice.Name != "" {
		return map[string]any{
			"type":     "function",
			"function": map[string]any{"name": choice.Name},
		}
	}
	if choice.Type != "" {
		return choice.Type
	}
	return "auto"
}

func formatOf(format ResponseFormat) *responseFormat {
	if format.Type == "json_schema" {
		return &responseFormat{
			Type: "json_schema",
			JSONSchema: &jsonSchema{
				Name:   format.Name,
				Schema: format.Schema,
				Strict: format.Strict,
			},
		}
	}
	return &responseFormat{Type: format.Type}
}
