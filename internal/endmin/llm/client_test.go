package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

const testKey = "test-secret"

type recorded struct {
	Method string
	Path   string
	Auth   string
	Body   map[string]any
}

type server struct {
	mu       sync.Mutex
	calls    []recorded
	statuses []int
	headers  []http.Header
	replies  []string
	handler  func(w http.ResponseWriter, r *http.Request) bool
}

func newServer(t *testing.T) (*server, *httptest.Server) {
	t.Helper()
	srv := &server{}
	hts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var parsed map[string]any
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Errorf("decode body: %v", err)
		}
		srv.mu.Lock()
		srv.calls = append(srv.calls, recorded{
			Method: r.Method,
			Path:   r.URL.Path,
			Auth:   r.Header.Get("Authorization"),
			Body:   parsed,
		})
		index := len(srv.calls) - 1
		srv.mu.Unlock()
		if srv.handler != nil && srv.handler(w, r) {
			return
		}
		status := http.StatusOK
		if index < len(srv.statuses) {
			status = srv.statuses[index]
			if index < len(srv.headers) && srv.headers[index] != nil {
				for name, values := range srv.headers[index] {
					for _, value := range values {
						w.Header().Add(name, value)
					}
				}
			}
		}
		reply := `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`
		if index < len(srv.replies) {
			reply = srv.replies[index]
		}
		w.WriteHeader(status)
		if _, err := io.WriteString(w, reply); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(hts.Close)
	return srv, hts
}

func (s *server) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *server) call(index int) recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[index]
}

type keys map[string]string

func (k keys) APIKey(_ context.Context, provider string) (string, error) {
	if key, ok := k[provider]; ok {
		return key, nil
	}
	return "", llm.ErrNoKey
}

func testClient(t *testing.T, url string, waiter func(context.Context, time.Duration) error) (*llm.Client, *[]time.Duration) {
	t.Helper()
	delays := &[]time.Duration{}
	client := &llm.Client{
		Providers: map[string]modelconfig.Provider{
			"test": {BaseURL: url, Tools: modelconfig.BoolPtr(true), JSONSchema: modelconfig.BoolPtr(true)},
		},
		Keys: keys{"test": testKey},
		Wait: func(ctx context.Context, delay time.Duration) error {
			*delays = append(*delays, delay)
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		},
	}
	if waiter != nil {
		client.Wait = waiter
	}
	return client, delays
}

func TestCompleteRequestShape(t *testing.T) {
	srv, hts := newServer(t)
	srv.replies = []string{`{"choices":[{"message":{"role":"assistant","content":"hello","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"a.go\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3}}`}
	client, _ := testClient(t, hts.URL, nil)
	response, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider:  "test",
		Model:     "model-a",
		Messages:  []llm.Message{{Role: "user", Content: "go"}},
		MaxTokens: 512,
		Tools: []llm.ToolSpec{{
			Name:        "read",
			Description: "Read a file",
			Parameters:  json.RawMessage(`{"type":"object"}`),
		}},
		ToolChoice:     &llm.ToolChoice{Type: "function", Name: "read"},
		ResponseFormat: &llm.ResponseFormat{Type: "json_schema", Name: "reply", Schema: json.RawMessage(`{"type":"object"}`), Strict: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "hello" {
		t.Fatalf("content = %q", response.Content)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Name != "read" || response.ToolCalls[0].Arguments != `{"path":"a.go"}` || response.ToolCalls[0].ID != "call_1" {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
	if response.FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %q", response.FinishReason)
	}
	if !strings.Contains(string(response.Usage), "prompt_tokens") {
		t.Fatalf("usage = %s", response.Usage)
	}
	if srv.count() != 1 {
		t.Fatalf("calls = %d", srv.count())
	}
	call := srv.call(0)
	if call.Method != http.MethodPost || call.Path != "/chat/completions" {
		t.Fatalf("request = %s %s", call.Method, call.Path)
	}
	if call.Auth != "Bearer "+testKey {
		t.Fatalf("authorization = %q", call.Auth)
	}
	if call.Body["model"] != "model-a" {
		t.Fatalf("model = %v", call.Body["model"])
	}
	if call.Body["max_tokens"] != float64(512) {
		t.Fatalf("max_tokens = %v", call.Body["max_tokens"])
	}
	format, ok := call.Body["response_format"].(map[string]any)
	if !ok || format["type"] != "json_schema" {
		t.Fatalf("response_format = %v", call.Body["response_format"])
	}
	schema, ok := format["json_schema"].(map[string]any)
	if !ok || schema["name"] != "reply" || schema["strict"] != true {
		t.Fatalf("json_schema = %v", format["json_schema"])
	}
	choice, ok := call.Body["tool_choice"].(map[string]any)
	if !ok || choice["type"] != "function" {
		t.Fatalf("tool_choice = %v", call.Body["tool_choice"])
	}
	tools, ok := call.Body["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %v", call.Body["tools"])
	}
}

func TestCompleteRetriesAfterRateLimit(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{http.StatusTooManyRequests, http.StatusOK}
	srv.headers = []http.Header{{"Retry-After": {"3"}}, nil}
	client, delays := testClient(t, hts.URL, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if srv.count() != 2 {
		t.Fatalf("calls = %d, want 2", srv.count())
	}
	if len(*delays) != 1 || (*delays)[0] != 3*time.Second {
		t.Fatalf("delays = %v, want the Retry-After value", *delays)
	}
}

func TestCompleteRetriesExhaustedOnServerError(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{500, 500, 500, 500, 500}
	client, delays := testClient(t, hts.URL, nil)
	_, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"})
	var httpError *llm.HTTPError
	if !errors.As(err, &httpError) || httpError.Status != 500 {
		t.Fatalf("err = %v, want an HTTPError 500", err)
	}
	if httpError.HTTPStatusCode() != 500 {
		t.Fatalf("HTTPStatusCode = %d", httpError.HTTPStatusCode())
	}
	if srv.count() != 4 {
		t.Fatalf("calls = %d, want 4", srv.count())
	}
	if len(*delays) != 3 {
		t.Fatalf("delays = %v, want 3 backoffs", *delays)
	}
	if !((*delays)[1] > (*delays)[0]) {
		t.Fatalf("delays = %v, want exponential backoff", *delays)
	}
}

func TestCompleteDoesNotRetryAuthErrors(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{http.StatusUnauthorized, http.StatusUnauthorized}
	client, delays := testClient(t, hts.URL, nil)
	_, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"})
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if srv.count() != 1 {
		t.Fatalf("calls = %d, want 1", srv.count())
	}
	if len(*delays) != 0 {
		t.Fatalf("delays = %v, want none", *delays)
	}
}

func TestCompleteRejectsAnOversizedResponse(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusOK)
		chunk := strings.Repeat("x", 4096)
		for range (8 << 20 / len(chunk)) + 2 {
			if _, err := io.WriteString(w, chunk); err != nil {
				return true
			}
		}
		return true
	}
	client, _ := testClient(t, hts.URL, nil)
	_, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"})
	if !errors.Is(err, llm.ErrResponseTooLarge) {
		t.Fatalf("err = %v, want ErrResponseTooLarge", err)
	}
}

func TestCompleteStopsWhenTheContextEndsDuringBackoff(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{http.StatusTooManyRequests, http.StatusOK}
	srv.headers = []http.Header{{"Retry-After": {"30"}}, nil}
	client, _ := testClient(t, hts.URL, nil)
	ctx, cancel := context.WithCancel(context.Background())
	client.Wait = func(ctx context.Context, delay time.Duration) error {
		if delay != 10*time.Second {
			t.Errorf("delay = %v, want Retry-After capped at 10s", delay)
		}
		cancel()
		return ctx.Err()
	}
	_, err := client.Complete(ctx, llm.ChatRequest{Provider: "test", Model: "m"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if srv.count() != 1 {
		t.Fatalf("calls = %d, want 1", srv.count())
	}
}

func TestCompleteRejectsUnknownProvidersAndMissingConfiguration(t *testing.T) {
	client := &llm.Client{
		Providers: map[string]modelconfig.Provider{"test": {}, "other": {BaseURL: "https://example.test/v1"}},
		Keys:      keys{"test": testKey, "other": testKey},
	}
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "nope", Model: "m"}); !errors.Is(err, llm.ErrUnknownProvider) {
		t.Fatalf("unknown provider err = %v", err)
	}
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"}); !errors.Is(err, llm.ErrNoBaseURL) {
		t.Fatalf("no base url err = %v", err)
	}
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "other", Model: " "}); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Fatalf("empty model err = %v", err)
	}
}

func TestCompleteReportsProviderErrors(t *testing.T) {
	srv, hts := newServer(t)
	srv.replies = []string{`{"error":{"message":"model overloaded","type":"server_error"}}`}
	client, _ := testClient(t, hts.URL, nil)
	_, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"})
	if !errors.Is(err, llm.ErrProviderError) || !strings.Contains(err.Error(), "model overloaded") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompleteWithoutKey(t *testing.T) {
	client := &llm.Client{
		Providers: map[string]modelconfig.Provider{"test": {BaseURL: "https://example.test/v1"}},
		Keys:      keys{},
	}
	_, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"})
	if !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
}

func TestCompleteSendsReasoningEffort(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, modelconfig.ProviderOpenAI, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: modelconfig.ProviderOpenAI, Model: "m", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	call := srv.call(0)
	if call.Body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %v", call.Body["reasoning_effort"])
	}
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: modelconfig.ProviderOpenAI, Model: "m"}); err != nil {
		t.Fatal(err)
	}
	call = srv.call(1)
	if _, ok := call.Body["reasoning_effort"]; ok {
		t.Fatalf("an empty reasoning_effort must be omitted: %v", call.Body["reasoning_effort"])
	}
}

func TestCompleteSuppressesReasoningEffortOnCustomEndpoints(t *testing.T) {
	srv, hts := newServer(t)
	plain := compatClient(hts.URL, "selfhosted", nil)
	if _, err := plain.Complete(context.Background(), llm.ChatRequest{Provider: "selfhosted", Model: "m", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.call(0).Body["reasoning_effort"]; ok {
		t.Fatalf("a custom endpoint received reasoning_effort: %v", srv.call(0).Body)
	}
	opted := compatClient(hts.URL, "selfhosted", &modelconfig.ProviderCompat{SupportsReasoningEffort: boolPtr(true)})
	if _, err := opted.Complete(context.Background(), llm.ChatRequest{Provider: "selfhosted", Model: "m", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	if srv.call(1).Body["reasoning_effort"] != "high" {
		t.Fatalf("the compat opt-in did not send reasoning_effort: %v", srv.call(1).Body)
	}
}

func TestCompleteAlwaysSendsMessageContent(t *testing.T) {
	srv, hts := newServer(t)
	client, _ := testClient(t, hts.URL, nil)
	req := llm.ChatRequest{Provider: "test", Model: "m", Messages: []llm.Message{
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1", Name: "grep", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "c1"},
	}}
	if _, err := client.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	messages, ok := srv.call(0).Body["messages"].([]any)
	if !ok || len(messages) != 3 {
		t.Fatalf("messages = %v", srv.call(0).Body["messages"])
	}
	for i, raw := range messages {
		message, _ := raw.(map[string]any)
		if content, ok := message["content"].(string); !ok {
			t.Fatalf("message %d content = %#v, want a string", i, message["content"])
		} else if i > 0 && content != "" {
			t.Fatalf("message %d content = %q", i, content)
		}
	}
}

// compatClient builds a client for one provider name with an optional compat
// override block, so a test can pin which wire knobs the resolver emits.
func compatClient(url, name string, compat *modelconfig.ProviderCompat) *llm.Client {
	return &llm.Client{
		Providers: map[string]modelconfig.Provider{
			name: {BaseURL: url, Tools: modelconfig.BoolPtr(true), Compat: compat},
		},
		Keys: keys{name: testKey},
	}
}

func boolPtr(value bool) *bool {
	return &value
}

// hasWireKey walks a decoded request body looking for one JSON key anywhere in
// the payload, so a nested marker like cache_control is caught as well.
func hasWireKey(body any, key string) bool {
	switch value := body.(type) {
	case map[string]any:
		for name, nested := range value {
			if name == key || hasWireKey(nested, key) {
				return true
			}
		}
	case []any:
		for _, nested := range value {
			if hasWireKey(nested, key) {
				return true
			}
		}
	}
	return false
}

func TestCompleteEmitsMaxCompletionTokensForReasoningModels(t *testing.T) {
	cfg := map[string]struct {
		model      string
		maxTokens  string
		otherField string
	}{
		"o1":    {model: "o1", maxTokens: "max_completion_tokens", otherField: "max_tokens"},
		"o3":    {model: "o3-mini", maxTokens: "max_completion_tokens", otherField: "max_tokens"},
		"gpt-5": {model: "gpt-5", maxTokens: "max_completion_tokens", otherField: "max_tokens"},
		"gpt4o": {model: "gpt-4o", maxTokens: "max_tokens", otherField: "max_completion_tokens"},
	}
	srv, hts := newServer(t)
	client := compatClient(hts.URL, modelconfig.ProviderOpenAI, nil)
	for _, name := range []string{"o1", "o3", "gpt-5", "gpt4o"} {
		tc := cfg[name]
		if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: modelconfig.ProviderOpenAI, Model: tc.model, MaxTokens: 321}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		body := srv.call(srv.count() - 1).Body
		if _, ok := body[tc.otherField]; ok {
			t.Fatalf("%s: %s must be omitted: %v", name, tc.otherField, body)
		}
		if body[tc.maxTokens] != float64(321) {
			t.Fatalf("%s: %s = %v", name, tc.maxTokens, body[tc.maxTokens])
		}
	}
}

func TestCompleteEmitsPromptCacheKeyForOpenAI(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, modelconfig.ProviderOpenAI, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider:       modelconfig.ProviderOpenAI,
		Model:          "gpt-5",
		CacheKey:       "session-1",
		CacheRetention: "long",
		Messages:       []llm.Message{{Role: "user", Content: "go"}},
	}); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	if body["prompt_cache_key"] != "session-1" {
		t.Fatalf("prompt_cache_key = %v", body["prompt_cache_key"])
	}
	if body["prompt_cache_retention"] != "24h" {
		t.Fatalf("prompt_cache_retention = %v", body["prompt_cache_retention"])
	}
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider:       modelconfig.ProviderOpenAI,
		Model:          "gpt-5",
		CacheKey:       "session-2",
		CacheRetention: "none",
		Messages:       []llm.Message{{Role: "user", Content: "go"}},
	}); err != nil {
		t.Fatal(err)
	}
	body = srv.call(1).Body
	if _, ok := body["prompt_cache_key"]; ok {
		t.Fatalf("a none retention still sent prompt_cache_key: %v", body)
	}
}

func TestCompleteSuppressesCacheKnobsOnCustomEndpoints(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, "selfhosted", nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider:       "selfhosted",
		Model:          "some-model",
		CacheKey:       "session-1",
		CacheRetention: "long",
		Messages:       []llm.Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "go"}},
	}); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	for _, field := range []string{"prompt_cache_key", "prompt_cache_retention", "cache_control", "stream_options"} {
		if hasWireKey(body, field) {
			t.Fatalf("a custom endpoint received %s: %v", field, body)
		}
	}
}

func TestCompleteHonorsExplicitCompatOverrides(t *testing.T) {
	srv, hts := newServer(t)
	enabled := compatClient(hts.URL, "selfhosted", &modelconfig.ProviderCompat{
		SupportsPromptCacheKey:       boolPtr(true),
		SupportsPromptCacheRetention: boolPtr(true),
	})
	if _, err := enabled.Complete(context.Background(), llm.ChatRequest{
		Provider:       "selfhosted",
		Model:          "some-model",
		CacheKey:       "session-1",
		CacheRetention: "long",
		Messages:       []llm.Message{{Role: "user", Content: "go"}},
	}); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	if body["prompt_cache_key"] != "session-1" || body["prompt_cache_retention"] != "24h" {
		t.Fatalf("body = %v, want the opted-in cache knobs", body)
	}

	disabled := compatClient(hts.URL, modelconfig.ProviderOpenAI, &modelconfig.ProviderCompat{
		SupportsPromptCacheKey:       boolPtr(false),
		SupportsPromptCacheRetention: boolPtr(false),
		UseMaxCompletionTokens:       boolPtr(false),
	})
	if _, err := disabled.Complete(context.Background(), llm.ChatRequest{
		Provider:       modelconfig.ProviderOpenAI,
		Model:          "gpt-5",
		MaxTokens:      99,
		CacheKey:       "session-2",
		CacheRetention: "long",
		Messages:       []llm.Message{{Role: "user", Content: "go"}},
	}); err != nil {
		t.Fatal(err)
	}
	body = srv.call(1).Body
	if _, ok := body["prompt_cache_key"]; ok {
		t.Fatalf("an explicit false still sent prompt_cache_key: %v", body)
	}
	if _, ok := body["prompt_cache_retention"]; ok {
		t.Fatalf("an explicit false still sent prompt_cache_retention: %v", body)
	}
	if body["max_tokens"] != float64(99) {
		t.Fatalf("max_tokens = %v, want the override to disable max_completion_tokens", body["max_tokens"])
	}
}

func TestCompleteMarksOpenRouterAnthropicContentParts(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, modelconfig.ProviderOpenRouter, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider: modelconfig.ProviderOpenRouter,
		Model:    "anthropic/claude-sonnet-4.5",
		Messages: []llm.Message{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: "reply"},
			{Role: "user", Content: "go"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	messages, ok := srv.call(0).Body["messages"].([]any)
	if !ok || len(messages) != 4 {
		t.Fatalf("messages = %v", srv.call(0).Body["messages"])
	}
	marked := func(index int) bool {
		message := messages[index].(map[string]any)
		parts, ok := message["content"].([]any)
		if !ok || len(parts) != 1 {
			return false
		}
		_, ok = parts[0].(map[string]any)["cache_control"].(map[string]any)
		return ok
	}
	if !marked(0) {
		t.Fatalf("system prompt = %v, want a cache_control part", messages[0])
	}
	if !marked(3) {
		t.Fatalf("last user message = %v, want a cache_control part", messages[3])
	}
	if marked(1) || marked(2) {
		t.Fatalf("only the system prompt and last user message take a marker: %v", messages)
	}
	control := messages[3].(map[string]any)["content"].([]any)[0].(map[string]any)["cache_control"].(map[string]any)
	if control["type"] != "ephemeral" {
		t.Fatalf("cache_control = %v", control)
	}
}

func TestCompleteSkipsCachePartsForNonAnthropicOpenRouterModels(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, modelconfig.ProviderOpenRouter, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider: modelconfig.ProviderOpenRouter,
		Model:    "openai/gpt-5",
		Messages: []llm.Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "go"}},
	}); err != nil {
		t.Fatal(err)
	}
	if hasWireKey(srv.call(0).Body, "cache_control") {
		t.Fatalf("a non-Claude OpenRouter model received cache_control: %v", srv.call(0).Body)
	}
}

func TestDefaultDoerHasNoBackstopTimeout(t *testing.T) {
	client, ok := llm.DefaultDoer().(*http.Client)
	if !ok || client.Timeout != 0 || client.CheckRedirect == nil {
		t.Fatalf("DefaultDoer() = %+v, want an http.Client without a timeout that still blocks redirects", client)
	}
	if err := client.CheckRedirect(&http.Request{}, nil); err == nil {
		t.Fatalf("CheckRedirect() = nil, want redirects blocked")
	}
}
