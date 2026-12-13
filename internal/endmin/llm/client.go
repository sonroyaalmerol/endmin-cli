package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

const (
	ChatCompletionsPath = "/chat/completions"
	ContentTypeJSON     = "application/json"

	maxResponseBytes  = 8 << 20
	maxErrorBodyBytes = 2 << 10
	maxRetries        = 3
	baseBackoff       = 250 * time.Millisecond
	maxBackoff        = 8 * time.Second
	maxRetryAfter     = 10 * time.Second

	CompletionTimeout = 10 * time.Minute
)

var (
	ErrNilContext       = errors.New("llm: nil context")
	ErrUnknownProvider  = errors.New("llm: unknown provider")
	ErrNoBaseURL        = errors.New("llm: the provider has no base URL")
	ErrInvalidRequest   = errors.New("llm: invalid completion request")
	ErrNoKey            = errors.New("llm: no API key")
	ErrKeyFileMode      = errors.New("llm: the key file mode is too permissive")
	ErrAuth             = errors.New("llm: authentication failed")
	ErrResponseTooLarge = errors.New("llm: the response is larger than 8 MiB")
	ErrNoChoices        = errors.New("llm: the response holds no choices")
	ErrProviderError    = errors.New("llm: the provider reported an error")
)

type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

var errRedirectBlocked = errors.New("llm: redirects disallowed")

func DefaultDoer() Doer {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirectBlocked
		},
	}
}

type KeySource interface {
	APIKey(ctx context.Context, provider string) (string, error)
}

type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("llm: http %d", e.Status)
	}
	return fmt.Sprintf("llm: http %d: %s", e.Status, e.Body)
}

func (e *HTTPError) HTTPStatusCode() int {
	return e.Status
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

type ToolSpec struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

type ToolChoice struct {
	Type string
	Name string
}

type ResponseFormat struct {
	Type   string
	Name   string
	Schema json.RawMessage
	Strict bool
}

type Message struct {
	Role       string
	Content    string
	ToolCalls  []ToolCall
	ToolCallID string
	Name       string
}

type ChatRequest struct {
	Provider        string
	Model           string
	Messages        []Message
	Tools           []ToolSpec
	ToolChoice      *ToolChoice
	ResponseFormat  *ResponseFormat
	MaxTokens       int
	ReasoningEffort string
}

type ChatResponse struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        json.RawMessage
}

type Delta struct {
	Content   string
	Reasoning string
}

type Client struct {
	Providers map[string]modelconfig.Provider
	Keys      KeySource
	Doer      Doer
	Wait      func(ctx context.Context, delay time.Duration) error
}

func NewClient(cfg modelconfig.Config, keys KeySource, doer Doer) *Client {
	return &Client{Providers: cfg.Providers, Keys: keys, Doer: doer}
}

func (c *Client) prepare(ctx context.Context, req ChatRequest, stream bool) (string, string, []byte, Doer, error) {
	if ctx == nil {
		return "", "", nil, nil, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return "", "", nil, nil, err
	}
	provider, ok := modelconfig.LookupProvider(c.Providers, req.Provider)
	if !ok {
		return "", "", nil, nil, fmt.Errorf("%w: %q", ErrUnknownProvider, req.Provider)
	}
	if strings.TrimSpace(provider.BaseURL) == "" {
		return "", "", nil, nil, fmt.Errorf("%w: %q", ErrNoBaseURL, req.Provider)
	}
	if strings.TrimSpace(req.Model) == "" {
		return "", "", nil, nil, fmt.Errorf("%w: the model id is empty", ErrInvalidRequest)
	}
	key, err := c.key(ctx, req.Provider)
	if err != nil {
		return "", "", nil, nil, err
	}
	wire := wireRequestFrom(req)
	if stream {
		wire.Stream = true
		wire.StreamOptions = &wireStreamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return "", "", nil, nil, fmt.Errorf("llm: encode the request: %w", err)
	}
	endpoint := strings.TrimRight(provider.BaseURL, "/") + ChatCompletionsPath
	doer := c.Doer
	if doer == nil {
		doer = DefaultDoer()
	}
	return endpoint, key, body, doer, nil
}

func (c *Client) Complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	endpoint, key, body, doer, err := c.prepare(ctx, req, false)
	if err != nil {
		return ChatResponse{}, err
	}
	var last error
	for attempt := 0; ; attempt++ {
		response, retry, delay, err := c.attempt(ctx, doer, endpoint, key, body)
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

func (c *Client) key(ctx context.Context, provider string) (string, error) {
	if c.Keys == nil {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	key, err := c.Keys.APIKey(ctx, provider)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(key) == "" {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	return key, nil
}

func (c *Client) wait(ctx context.Context, delay time.Duration) error {
	if c.Wait != nil {
		return c.Wait(ctx, delay)
	}
	return waitFor(ctx, delay)
}

func waitFor(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func backoff(attempt int) time.Duration {
	delay := baseBackoff
	for range attempt {
		delay *= 2
		if delay >= maxBackoff {
			return maxBackoff
		}
	}
	return min(delay, maxBackoff)
}

func newAttemptRequest(ctx context.Context, endpoint, key string, body []byte, accept string) (*http.Request, context.CancelFunc, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, CompletionTimeout)
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("llm: build the request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", ContentTypeJSON)
	req.Header.Set("Accept", accept)
	return req, cancel, nil
}

func statusError(resp *http.Response, data []byte) (bool, time.Duration, error) {
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return false, 0, fmt.Errorf("%w: http %d", ErrAuth, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		delay, ok := retryAfter(resp)
		if !ok {
			delay = 0
		}
		return true, delay, newHTTPError(resp.StatusCode, data)
	case resp.StatusCode >= 500:
		return true, 0, newHTTPError(resp.StatusCode, data)
	default:
		return false, 0, newHTTPError(resp.StatusCode, data)
	}
}

func (c *Client) attempt(ctx context.Context, doer Doer, endpoint, key string, body []byte) (ChatResponse, bool, time.Duration, error) {
	req, cancel, err := newAttemptRequest(ctx, endpoint, key, body, ContentTypeJSON)
	if err != nil {
		return ChatResponse{}, false, 0, err
	}
	defer cancel()

	resp, err := doer.Do(req)
	if err != nil {
		return ChatResponse{}, false, 0, fmt.Errorf("llm: send the request: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return ChatResponse{}, false, 0, fmt.Errorf("llm: read the response: %w", readErr)
	}
	if closeErr != nil {
		return ChatResponse{}, false, 0, fmt.Errorf("llm: close the response: %w", closeErr)
	}
	if len(data) > maxResponseBytes {
		return ChatResponse{}, false, 0, ErrResponseTooLarge
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		response, err := decodeResponse(data)
		return response, false, 0, err
	}
	retry, delay, err := statusError(resp, data)
	return ChatResponse{}, retry, delay, err
}

func newHTTPError(status int, body []byte) *HTTPError {
	return &HTTPError{Status: status, Body: trimBody(body, maxErrorBodyBytes)}
}

func trimBody(body []byte, limit int) string {
	text := strings.TrimSpace(string(body))
	if len(text) > limit {
		text = text[:limit]
	}
	return strings.TrimSpace(strings.ToValidUTF8(text, ""))
}

func retryAfter(resp *http.Response) (time.Duration, bool) {
	value := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if value == "" {
		return 0, false
	}
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds < 0 {
		return 0, false
	}
	delay := min(time.Duration(seconds)*time.Second, maxRetryAfter)
	return delay, true
}

type wireMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
}

type wireToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

type wireTool struct {
	Type     string       `json:"type"`
	Function wireToolSpec `json:"function"`
}

type wireToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type wireResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema *wireJSONSchema `json:"json_schema,omitempty"`
}

type wireJSONSchema struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Strict bool            `json:"strict,omitempty"`
}

type wireRequest struct {
	Model           string              `json:"model"`
	Messages        []wireMessage       `json:"messages"`
	Tools           []wireTool          `json:"tools,omitempty"`
	ToolChoice      any                 `json:"tool_choice,omitempty"`
	ResponseFormat  *wireResponseFormat `json:"response_format,omitempty"`
	MaxTokens       int                 `json:"max_tokens,omitempty"`
	ReasoningEffort string              `json:"reasoning_effort,omitempty"`
	Stream          bool                `json:"stream,omitempty"`
	StreamOptions   *wireStreamOptions  `json:"stream_options,omitempty"`
}

type wireResponseMessage struct {
	Role             string         `json:"role"`
	Content          string         `json:"content"`
	Reasoning        string         `json:"reasoning"`
	ReasoningContent string         `json:"reasoning_content"`
	ToolCalls        []wireToolCall `json:"tool_calls"`
}

type wireResponse struct {
	Choices []struct {
		Message      wireResponseMessage `json:"message"`
		FinishReason string              `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func wireRequestFrom(req ChatRequest) wireRequest {
	out := wireRequest{Model: req.Model, MaxTokens: req.MaxTokens, ReasoningEffort: req.ReasoningEffort}
	for _, message := range req.Messages {
		wire := wireMessage{
			Role:       message.Role,
			Content:    message.Content,
			ToolCallID: message.ToolCallID,
			Name:       message.Name,
		}
		for _, call := range message.ToolCalls {
			wire.ToolCalls = append(wire.ToolCalls, wireToolCall{
				ID:       call.ID,
				Type:     "function",
				Function: wireFunction{Name: call.Name, Arguments: call.Arguments},
			})
		}
		out.Messages = append(out.Messages, wire)
	}
	for _, tool := range req.Tools {
		out.Tools = append(out.Tools, wireTool{
			Type:     "function",
			Function: wireToolSpec(tool),
		})
	}
	if req.ToolChoice != nil {
		out.ToolChoice = wireToolChoice(*req.ToolChoice)
	}
	if req.ResponseFormat != nil {
		out.ResponseFormat = wireFormat(*req.ResponseFormat)
	}
	return out
}

func wireToolChoice(choice ToolChoice) any {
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

func wireFormat(format ResponseFormat) *wireResponseFormat {
	if format.Type == "json_schema" {
		return &wireResponseFormat{
			Type: "json_schema",
			JSONSchema: &wireJSONSchema{
				Name:   format.Name,
				Schema: format.Schema,
				Strict: format.Strict,
			},
		}
	}
	return &wireResponseFormat{Type: format.Type}
}

func decodeResponse(data []byte) (ChatResponse, error) {
	var payload wireResponse
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&payload); err != nil {
		return ChatResponse{}, fmt.Errorf("llm: decode the response: %w", err)
	}
	if payload.Error != nil && payload.Error.Message != "" {
		return ChatResponse{}, fmt.Errorf("%w: %s", ErrProviderError, payload.Error.Message)
	}
	if len(payload.Choices) == 0 {
		return ChatResponse{}, ErrNoChoices
	}
	choice := payload.Choices[0]
	reasoning := choice.Message.Reasoning
	if reasoning == "" {
		reasoning = choice.Message.ReasoningContent
	}
	out := ChatResponse{
		Content:      choice.Message.Content,
		Reasoning:    reasoning,
		FinishReason: choice.FinishReason,
		Usage:        payload.Usage,
	}
	for _, call := range choice.Message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
		})
	}
	return out, nil
}
