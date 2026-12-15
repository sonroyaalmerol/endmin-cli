package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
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
		Providers: map[string]spec.Provider{
			"test": {BaseURL: url, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)},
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
		Providers: map[string]spec.Provider{"test": {}, "other": {BaseURL: "https://example.test/v1"}},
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
		Providers: map[string]spec.Provider{"test": {BaseURL: "https://example.test/v1"}},
		Keys:      keys{},
	}
	_, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"})
	if !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
}

func TestCompleteSendsReasoningEffort(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, spec.ProviderOpenAI, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: spec.ProviderOpenAI, Model: "m", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	call := srv.call(0)
	if call.Body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %v", call.Body["reasoning_effort"])
	}
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: spec.ProviderOpenAI, Model: "m"}); err != nil {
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
	opted := compatClient(hts.URL, "selfhosted", &spec.ProviderCompat{SupportsReasoningEffort: boolPtr(true)})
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
func compatClient(url, name string, compat *spec.ProviderCompat) *llm.Client {
	return &llm.Client{
		Providers: map[string]spec.Provider{
			name: {BaseURL: url, Tools: spec.BoolPtr(true), Compat: compat},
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
	client := compatClient(hts.URL, spec.ProviderOpenAI, nil)
	for _, name := range []string{"o1", "o3", "gpt-5", "gpt4o"} {
		tc := cfg[name]
		if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: spec.ProviderOpenAI, Model: tc.model, MaxTokens: 321}); err != nil {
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
	client := compatClient(hts.URL, spec.ProviderOpenAI, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider:       spec.ProviderOpenAI,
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
		Provider:       spec.ProviderOpenAI,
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
	enabled := compatClient(hts.URL, "selfhosted", &spec.ProviderCompat{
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

	disabled := compatClient(hts.URL, spec.ProviderOpenAI, &spec.ProviderCompat{
		SupportsPromptCacheKey:       boolPtr(false),
		SupportsPromptCacheRetention: boolPtr(false),
		UseMaxCompletionTokens:       boolPtr(false),
	})
	if _, err := disabled.Complete(context.Background(), llm.ChatRequest{
		Provider:       spec.ProviderOpenAI,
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
	client := compatClient(hts.URL, spec.ProviderOpenRouter, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider: spec.ProviderOpenRouter,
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
	client := compatClient(hts.URL, spec.ProviderOpenRouter, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider: spec.ProviderOpenRouter,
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

func writeKey(t *testing.T, dir, provider, key string, perm os.FileMode) {
	t.Helper()
	keysDir := filepath.Join(dir, llm.KeysDirName)
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, provider), []byte(key), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(keysDir, provider), perm); err != nil {
		t.Fatal(err)
	}
}

func TestKeyResolutionOrder(t *testing.T) {
	dir := t.TempDir()
	writeKey(t, dir, "zai", "  file-key\n", 0o600)
	env := map[string]string{
		"ZAI_API_KEY": "generic-key",
		"CUSTOM_ZAI":  "configured-key",
	}
	resolver := llm.KeyResolver{
		Providers: map[string]spec.Provider{"zai": {APIKeyEnv: "CUSTOM_ZAI"}},
		AgentDir:  dir,
		Env: func(name string) string {
			return env[name]
		},
	}
	key, err := resolver.APIKey(context.Background(), "zai")
	if err != nil {
		t.Fatal(err)
	}
	if key != "configured-key" {
		t.Fatalf("key = %q, want the configured env var", key)
	}
	delete(env, "CUSTOM_ZAI")
	key, err = resolver.APIKey(context.Background(), "zai")
	if err != nil {
		t.Fatal(err)
	}
	if key != "generic-key" {
		t.Fatalf("key = %q, want <PROVIDER>_API_KEY", key)
	}
	delete(env, "ZAI_API_KEY")
	key, err = resolver.APIKey(context.Background(), "zai")
	if err != nil {
		t.Fatal(err)
	}
	if key != "file-key" {
		t.Fatalf("key = %q, want the trimmed file key", key)
	}
}

func TestKeyFileMustBePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits do not exist on Windows")
	}
	dir := t.TempDir()
	writeKey(t, dir, "zai", "file-key", 0o644)
	resolver := llm.KeyResolver{AgentDir: dir, Env: func(string) string { return "" }}
	_, err := resolver.APIKey(context.Background(), "zai")
	if !errors.Is(err, llm.ErrKeyFileMode) {
		t.Fatalf("err = %v, want ErrKeyFileMode", err)
	}
}

func TestKeyFileMissing(t *testing.T) {
	resolver := llm.KeyResolver{AgentDir: t.TempDir(), Env: func(string) string { return "" }}
	_, err := resolver.APIKey(context.Background(), "zai")
	if !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
	if _, err := (llm.KeyResolver{Env: func(string) string { return "" }}).APIKey(context.Background(), "zai"); !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("no agent dir err = %v, want ErrNoKey", err)
	}
}

func TestKeyResolutionRejectsPathLikeProviders(t *testing.T) {
	resolver := llm.KeyResolver{AgentDir: t.TempDir(), Env: func(string) string { return "" }}
	for _, provider := range []string{"", "..", "../zai", `a\b`} {
		if _, err := resolver.APIKey(context.Background(), provider); !errors.Is(err, llm.ErrUnknownProvider) {
			t.Fatalf("provider %q err = %v, want ErrUnknownProvider", provider, err)
		}
	}
}

func TestKeyResolutionNeedsAContext(t *testing.T) {
	resolver := llm.KeyResolver{Env: func(string) string { return "" }}
	var nilCtx context.Context
	if _, err := resolver.APIKey(nilCtx, "zai"); !errors.Is(err, llm.ErrNilContext) {
		t.Fatalf("err = %v, want ErrNilContext", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := resolver.APIKey(ctx, "zai"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

type secretSource map[string]string

func (s secretSource) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
}

type failingSource struct{}

func (failingSource) Secret(string) (string, bool, error) {
	return "", false, errors.New("secret lookup failed")
}

func TestKeyResolutionPrefersTheSecret(t *testing.T) {
	dir := t.TempDir()
	writeKey(t, dir, "zai", "file-key", 0o600)
	resolver := llm.KeyResolver{
		Providers: map[string]spec.Provider{"zai": {APIKeyEnv: "CUSTOM_ZAI"}},
		AgentDir:  dir,
		Env:       func(string) string { return "env-key" },
		Secrets:   secretSource{"provider/zai": "  secret-key\n"},
	}
	key, err := resolver.APIKey(context.Background(), "zai")
	if err != nil {
		t.Fatal(err)
	}
	if key != "secret-key" {
		t.Fatalf("key = %q, want the trimmed secret", key)
	}
}

func TestKeyResolutionWithoutASecretNeverFallsBack(t *testing.T) {
	dir := t.TempDir()
	writeKey(t, dir, "zai", "file-key", 0o600)
	resolver := llm.KeyResolver{
		AgentDir: dir,
		Env:      func(string) string { return "env-key" },
		Secrets:  secretSource{},
	}
	if _, err := resolver.APIKey(context.Background(), "zai"); !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
	if _, err := (llm.KeyResolver{Secrets: secretSource{"provider/zai": "  "}}).APIKey(context.Background(), "zai"); !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("blank secret err = %v, want ErrNoKey", err)
	}
}

func TestKeyResolutionReportsSecretErrors(t *testing.T) {
	resolver := llm.KeyResolver{Env: func(string) string { return "env-key" }, Secrets: failingSource{}}
	if _, err := resolver.APIKey(context.Background(), "zai"); err == nil || errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want the secret lookup failure", err)
	}
	if _, err := resolver.APIKey(context.Background(), "../zai"); !errors.Is(err, llm.ErrUnknownProvider) {
		t.Fatalf("err = %v, want ErrUnknownProvider", err)
	}
}

func TestParseUsage(t *testing.T) {
	t.Run("openai cached tokens detail", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"prompt_tokens": 1200,
			"completion_tokens": 80,
			"total_tokens": 1280,
			"prompt_tokens_details": {"cached_tokens": 1024}
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		want := llm.Usage{PromptTokens: 1200, CompletionTokens: 80, TotalTokens: 1280, CacheReadTokens: 1024}
		if usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})

	t.Run("openrouter and gemini and groq share the openai shape", func(t *testing.T) {
		for name, raw := range map[string]string{
			"openrouter": `{"prompt_tokens":300,"completion_tokens":30,"total_tokens":330,"prompt_tokens_details":{"cached_tokens":256}}`,
			"gemini":     `{"prompt_tokens":300,"completion_tokens":30,"total_tokens":330,"prompt_tokens_details":{"cached_tokens":256}}`,
			"groq":       `{"prompt_tokens":300,"completion_tokens":30,"total_tokens":330,"prompt_tokens_details":{"cached_tokens":256}}`,
		} {
			usage, ok := llm.ParseUsage(json.RawMessage(raw))
			if !ok {
				t.Fatalf("%s: ParseUsage reported an empty usage", name)
			}
			if usage.PromptTokens != 300 || usage.CacheReadTokens != 256 {
				t.Fatalf("%s: usage = %+v, want 300 prompt with 256 cache reads", name, usage)
			}
		}
	})

	t.Run("deepseek cache hit tokens", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"prompt_tokens": 900,
			"completion_tokens": 60,
			"total_tokens": 960,
			"prompt_cache_hit_tokens": 640,
			"prompt_cache_miss_tokens": 260
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		if usage.CacheReadTokens != 640 {
			t.Fatalf("CacheReadTokens = %d, want 640", usage.CacheReadTokens)
		}
		if usage.CacheWriteTokens != 0 {
			t.Fatalf("CacheWriteTokens = %d, want a miss to stay a miss", usage.CacheWriteTokens)
		}
		if usage.PromptTokens != 900 || usage.CompletionTokens != 60 {
			t.Fatalf("usage = %+v, want the reported prompt and completion counts", usage)
		}
	})

	t.Run("anthropic input and cache split sums into the prompt", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"input_tokens": 100,
			"output_tokens": 40,
			"cache_read_input_tokens": 2000,
			"cache_creation_input_tokens": 300
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		want := llm.Usage{PromptTokens: 2400, CompletionTokens: 40, TotalTokens: 2440, CacheReadTokens: 2000, CacheWriteTokens: 300}
		if usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})

	t.Run("anthropic without cache counts", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{"input_tokens":70,"output_tokens":7}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		want := llm.Usage{PromptTokens: 70, CompletionTokens: 7, TotalTokens: 77}
		if usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})

	t.Run("zero cache counts are not reported as cache reads", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":0}}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		if usage.CacheReadTokens != 0 || usage.CacheWriteTokens != 0 {
			t.Fatalf("usage = %+v, want no cache traffic", usage)
		}
	})

	t.Run("empty and malformed payloads report nothing", func(t *testing.T) {
		for name, raw := range map[string]string{
			"empty":     "",
			"spaces":    "   ",
			"null":      "null",
			"spaced":    " null ",
			"malformed": `{"prompt_tokens":`,
			"array":     `[1,2,3]`,
			"zeros":     `{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`,
		} {
			if usage, ok := llm.ParseUsage(json.RawMessage(raw)); ok || usage != (llm.Usage{}) {
				t.Fatalf("%s: ParseUsage(%q) = %+v, %v; want a zero usage and false", name, raw, usage, ok)
			}
		}
	})
}

type anthropicCall struct {
	Method         string
	Path           string
	APIKey         string
	Version        string
	Authorization  string
	Accept         string
	Body           map[string]any
	RawBody        string
	RequestHeaders http.Header
}

type anthropicServer struct {
	mu       sync.Mutex
	calls    []anthropicCall
	reply    string
	stream   []string
	status   int
	streamed bool
}

func newAnthropicServer(t *testing.T) (*anthropicServer, *httptest.Server) {
	t.Helper()
	srv := &anthropicServer{status: http.StatusOK}
	srv.reply = `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`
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
		srv.calls = append(srv.calls, anthropicCall{
			Method:         r.Method,
			Path:           r.URL.Path,
			APIKey:         r.Header.Get("x-api-key"),
			Version:        r.Header.Get("anthropic-version"),
			Authorization:  r.Header.Get("Authorization"),
			Accept:         r.Header.Get("Accept"),
			Body:           parsed,
			RawBody:        string(body),
			RequestHeaders: r.Header.Clone(),
		})
		reply, status, stream, chunks := srv.reply, srv.status, srv.streamed, srv.stream
		srv.mu.Unlock()
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(status)
			for _, chunk := range chunks {
				if _, err := io.WriteString(w, chunk); err != nil {
					return
				}
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if _, err := io.WriteString(w, reply); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(hts.Close)
	return srv, hts
}

func (s *anthropicServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *anthropicServer) call(index int) anthropicCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[index]
}

func anthropicClient(url string) *llm.Client {
	return &llm.Client{
		Providers: map[string]spec.Provider{
			"anthropic": {BaseURL: url, API: spec.DialectAnthropicMessages, Tools: spec.BoolPtr(true)},
		},
		Keys: keys{"anthropic": testKey},
	}
}

func anthropicRequest() llm.ChatRequest {
	return llm.ChatRequest{
		Provider: "anthropic",
		Model:    "claude-sonnet-4-5",
		Messages: []llm.Message{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: "go"},
		},
		Tools: []llm.ToolSpec{{
			Name:        "read",
			Description: "Read a file",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		MaxTokens: 256,
	}
}

func TestAnthropicRequestWire(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), anthropicRequest()); err != nil {
		t.Fatal(err)
	}
	call := srv.call(0)
	if call.Method != http.MethodPost {
		t.Fatalf("method = %s", call.Method)
	}
	if !strings.HasSuffix(call.Path, llm.AnthropicMessagesPath) {
		t.Fatalf("path = %q, want the native %s endpoint", call.Path, llm.AnthropicMessagesPath)
	}
	if call.APIKey != testKey {
		t.Fatalf("x-api-key = %q", call.APIKey)
	}
	if call.Version == "" {
		t.Fatal("anthropic-version header is missing")
	}
	if call.Authorization != "" {
		t.Fatalf("Authorization = %q, want the native dialect to use x-api-key only", call.Authorization)
	}
	if call.Body["model"] != "claude-sonnet-4-5" || call.Body["max_tokens"] != float64(256) {
		t.Fatalf("body = %v", call.Body)
	}
	if _, ok := call.Body["messages"].([]any); !ok {
		t.Fatalf("messages = %v", call.Body["messages"])
	}
}

func TestAnthropicDefaultMaxTokens(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.MaxTokens = 0
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got, ok := srv.call(0).Body["max_tokens"].(float64); !ok || got <= 0 {
		t.Fatalf("max_tokens = %v, want a positive default", srv.call(0).Body["max_tokens"])
	}
}

func TestAnthropicCacheBreakpoints(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.CacheRetention = "short"
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	system, ok := body["system"].([]any)
	if !ok || len(system) == 0 {
		t.Fatalf("system = %v", body["system"])
	}
	if control, ok := system[len(system)-1].(map[string]any)["cache_control"].(map[string]any); !ok || control["type"] != "ephemeral" {
		t.Fatalf("system cache_control = %v", system[len(system)-1])
	}
	if _, ok := system[len(system)-1].(map[string]any)["cache_control"].(map[string]any)["ttl"]; ok {
		t.Fatalf("a short retention must not send a ttl: %v", system[len(system)-1])
	}
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("tools = %v", body["tools"])
	}
	if _, ok := tools[len(tools)-1].(map[string]any)["cache_control"].(map[string]any); !ok {
		t.Fatalf("last tool cache_control = %v", tools[len(tools)-1])
	}
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) == 0 {
		t.Fatalf("messages = %v", body["messages"])
	}
	last := messages[len(messages)-1].(map[string]any)
	blocks, ok := last["content"].([]any)
	if !ok || len(blocks) == 0 {
		t.Fatalf("last message content = %v", last["content"])
	}
	if _, ok := blocks[len(blocks)-1].(map[string]any)["cache_control"].(map[string]any); !ok {
		t.Fatalf("last user block cache_control = %v", blocks[len(blocks)-1])
	}
}

func TestAnthropicCacheRetentionLongAndNone(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	long := anthropicRequest()
	long.CacheRetention = "long"
	if _, err := client.Complete(context.Background(), long); err != nil {
		t.Fatal(err)
	}
	system := srv.call(0).Body["system"].([]any)
	control, ok := system[len(system)-1].(map[string]any)["cache_control"].(map[string]any)
	if !ok || control["ttl"] != "1h" {
		t.Fatalf("long retention cache_control = %v, want a 1h ttl", system[len(system)-1])
	}

	disabled := anthropicRequest()
	disabled.CacheRetention = "none"
	if _, err := client.Complete(context.Background(), disabled); err != nil {
		t.Fatal(err)
	}
	if raw := srv.call(1).RawBody; strings.Contains(raw, "cache_control") {
		t.Fatalf("a none retention still sent cache_control: %s", raw)
	}
}

func TestAnthropicCoalescesToolResults(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.Messages = []llm.Message{
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "a", Content: "first"},
		{Role: "tool", ToolCallID: "b", Content: "second"},
	}
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	messages, ok := srv.call(0).Body["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %v", srv.call(0).Body["messages"])
	}
	if len(messages) != 3 {
		t.Fatalf("messages = %v, want user, assistant and one coalesced user", messages)
	}
	for i, raw := range messages {
		message := raw.(map[string]any)
		if i == 0 && message["role"] != "user" {
			t.Fatalf("message %d = %v", i, message)
		}
		if i == 1 && message["role"] != "assistant" {
			t.Fatalf("message %d = %v", i, message)
		}
		if i == 2 && message["role"] != "user" {
			t.Fatalf("tool results must become a user message: %v", message)
		}
	}
	last := messages[2].(map[string]any)
	blocks := last["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("tool result blocks = %v, want two", blocks)
	}
	for i, want := range []string{"a", "b"} {
		block := blocks[i].(map[string]any)
		if block["type"] != "tool_result" || block["tool_use_id"] != want {
			t.Fatalf("block %d = %v", i, block)
		}
	}
}

func TestAnthropicToolChoiceMapping(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	for _, tc := range []struct {
		name   string
		choice llm.ToolChoice
		want   string
	}{
		{"tool", llm.ToolChoice{Type: "tool", Name: "read"}, "tool"},
		{"function", llm.ToolChoice{Type: "function", Name: "read"}, "tool"},
		{"any", llm.ToolChoice{Type: "any"}, "any"},
		{"none", llm.ToolChoice{Type: "none"}, "none"},
		{"auto", llm.ToolChoice{Type: "auto"}, "auto"},
	} {
		req := anthropicRequest()
		choice := tc.choice
		req.ToolChoice = &choice
		if _, err := client.Complete(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got, ok := srv.call(srv.count() - 1).Body["tool_choice"].(map[string]any)
		if !ok || got["type"] != tc.want {
			t.Fatalf("%s: tool_choice = %v, want type %q", tc.name, srv.count(), tc.want)
		}
		if tc.want == "tool" {
			if got["name"] != "read" {
				t.Fatalf("%s: tool_choice = %v, want the tool name", tc.name, got)
			}
		}
	}
}

func TestAnthropicResponseDecode(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.reply = `{
		"content": [
			{"type": "thinking", "thinking": "weigh the options"},
			{"type": "text", "text": "here"},
			{"type": "tool_use", "id": "call_1", "name": "read", "input": {"path": "a.go"}}
		],
		"stop_reason": "tool_use",
		"usage": {"input_tokens": 100, "output_tokens": 20, "cache_read_input_tokens": 60, "cache_creation_input_tokens": 10}
	}`
	response, err := anthropicClient(hts.URL).Complete(context.Background(), anthropicRequest())
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "here" {
		t.Fatalf("content = %q", response.Content)
	}
	if response.Reasoning != "weigh the options" {
		t.Fatalf("reasoning = %q", response.Reasoning)
	}
	if response.FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %q", response.FinishReason)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].ID != "call_1" || response.ToolCalls[0].Name != "read" {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
	var arguments map[string]any
	if err := json.Unmarshal([]byte(response.ToolCalls[0].Arguments), &arguments); err != nil {
		t.Fatalf("tool arguments = %q: %v", response.ToolCalls[0].Arguments, err)
	}
	if arguments["path"] != "a.go" {
		t.Fatalf("tool arguments = %v", arguments)
	}
	usage, ok := llm.ParseUsage(response.Usage)
	if !ok {
		t.Fatalf("usage = %s, want a parseable payload", response.Usage)
	}
	if usage.PromptTokens != 170 || usage.CompletionTokens != 20 || usage.CacheReadTokens != 60 || usage.CacheWriteTokens != 10 {
		t.Fatalf("usage = %+v, want the normalized anthropic split", usage)
	}
}

func TestAnthropicStopReasonMapping(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	for raw, want := range map[string]string{
		"end_turn":      "stop",
		"stop_sequence": "stop",
		"max_tokens":    "length",
		"tool_use":      "tool_calls",
		"refusal":       "content_filter",
	} {
		srv.reply = `{"content":[{"type":"text","text":"x"}],"stop_reason":"` + raw + `"}`
		response, err := client.Complete(context.Background(), anthropicRequest())
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if response.FinishReason != want {
			t.Fatalf("%s: finish reason = %q, want %q", raw, response.FinishReason, want)
		}
	}
}

func TestAnthropicProviderError(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.reply = `{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`
	_, err := anthropicClient(hts.URL).Complete(context.Background(), anthropicRequest())
	if err == nil || !strings.Contains(err.Error(), "overloaded") {
		t.Fatalf("err = %v, want the provider error message", err)
	}
}

func anthropicSSE(events ...string) []string {
	out := make([]string, 0, len(events))
	for _, event := range events {
		out = append(out, "event: ignored\n\ndata: "+event+"\n\n")
	}
	out = append(out, "data: [DONE]\n\n")
	return out
}

func TestAnthropicStreaming(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":2000,"cache_creation_input_tokens":300}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"think"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hel"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"lo"}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_1","name":"read"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"a.go\"}"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	)
	var deltas []llm.Delta
	response, err := anthropicClient(hts.URL).Stream(context.Background(), anthropicRequest(), func(delta llm.Delta) {
		deltas = append(deltas, delta)
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "Hello" {
		t.Fatalf("content = %q", response.Content)
	}
	if response.Reasoning != "think" {
		t.Fatalf("reasoning = %q", response.Reasoning)
	}
	if response.FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %q", response.FinishReason)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Arguments != `{"path":"a.go"}` || response.ToolCalls[0].ID != "call_1" || response.ToolCalls[0].Name != "read" {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
	if len(deltas) < 3 {
		t.Fatalf("deltas = %+v, want the streamed reasoning and text", deltas)
	}
	usage, ok := llm.ParseUsage(response.Usage)
	if !ok {
		t.Fatalf("usage = %s, want the merged usage payload", response.Usage)
	}
	if usage.PromptTokens != 2400 || usage.CompletionTokens != 9 || usage.CacheReadTokens != 2000 || usage.CacheWriteTokens != 300 {
		t.Fatalf("usage = %+v, want message_start prompt plus message_delta output", usage)
	}
	if call := srv.call(0); call.Accept != "text/event-stream, application/json" {
		t.Fatalf("accept = %q", call.Accept)
	}
}

func TestAnthropicCoalescesConsecutiveAssistantTurns(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.Messages = []llm.Message{
		{Role: "user", Content: "go"},
		{Role: "assistant", Content: "first half"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "a", Content: "output"},
		{Role: "assistant", Content: "done"},
	}
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	messages, ok := srv.call(0).Body["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %v", srv.call(0).Body["messages"])
	}
	var roles []string
	for _, raw := range messages {
		roles = append(roles, raw.(map[string]any)["role"].(string))
	}
	want := []string{"user", "assistant", "user", "assistant"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	blocks, ok := messages[1].(map[string]any)["content"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("coalesced assistant blocks = %v, want the text and the tool_use", messages[1])
	}
	if blocks[0].(map[string]any)["type"] != "text" || blocks[1].(map[string]any)["type"] != "tool_use" {
		t.Fatalf("coalesced assistant blocks = %v", blocks)
	}
}

func TestAnthropicReasoningEffortEnablesThinking(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	for _, tc := range []struct {
		effort string
		budget float64
	}{
		{"low", 2048},
		{"medium", 4096},
		{"high", 8192},
		{"xhigh", 16384},
		{"MAX", 16384},
	} {
		req := anthropicRequest()
		req.ReasoningEffort = tc.effort
		if _, err := client.Complete(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", tc.effort, err)
		}
		body := srv.call(srv.count() - 1).Body
		thinking, ok := body["thinking"].(map[string]any)
		if !ok {
			t.Fatalf("%s: thinking = %v, want an enabled budget", tc.effort, body["thinking"])
		}
		if thinking["type"] != "enabled" || thinking["budget_tokens"] != tc.budget {
			t.Fatalf("%s: thinking = %v, want budget %v", tc.effort, thinking, tc.budget)
		}
		maxTokens, ok := body["max_tokens"].(float64)
		if !ok || maxTokens <= tc.budget {
			t.Fatalf("%s: max_tokens = %v, want it above the %v budget", tc.effort, body["max_tokens"], tc.budget)
		}
	}
	for _, effort := range []string{"", "none", "off"} {
		req := anthropicRequest()
		req.ReasoningEffort = effort
		if _, err := client.Complete(context.Background(), req); err != nil {
			t.Fatalf("%q: %v", effort, err)
		}
		if _, ok := srv.call(srv.count() - 1).Body["thinking"]; ok {
			t.Fatalf("%q sent a thinking config: %v", effort, srv.call(srv.count() - 1).Body["thinking"])
		}
	}
}

func TestAnthropicCacheBreakpointsSkipToolResults(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.CacheRetention = "short"
	req.Messages = []llm.Message{
		{Role: "system", Content: "be brief"},
		{Role: "system", Content: "and exact"},
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "a", Content: "first"},
		{Role: "tool", ToolCallID: "b", Content: "second"},
	}
	req.Tools = append(req.Tools, llm.ToolSpec{
		Name:        "write",
		Description: "Write a file",
		Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
	})
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	marked := 0
	for _, raw := range body["system"].([]any) {
		if _, ok := raw.(map[string]any)["cache_control"].(map[string]any); ok {
			marked++
		}
	}
	for _, raw := range body["tools"].([]any) {
		if _, ok := raw.(map[string]any)["cache_control"].(map[string]any); ok {
			marked++
		}
	}
	for _, raw := range body["messages"].([]any) {
		for _, block := range raw.(map[string]any)["content"].([]any) {
			typed := block.(map[string]any)
			control, ok := typed["cache_control"].(map[string]any)
			if !ok {
				continue
			}
			if typed["type"] == "tool_result" {
				t.Fatalf("a tool_result block carries cache_control: %v", typed)
			}
			if control["type"] != "ephemeral" {
				t.Fatalf("cache_control = %v", control)
			}
			marked++
		}
	}
	if marked > 4 {
		t.Fatalf("cache breakpoints = %d, want at most 4", marked)
	}
	if marked < 3 {
		t.Fatalf("cache breakpoints = %d, want the system, tool and user anchors", marked)
	}
}

func TestAnthropicStreamRequiresMessageStop(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":10}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half"}}`,
	)
	_, err := anthropicClient(hts.URL).Stream(context.Background(), anthropicRequest(), nil)
	if !errors.Is(err, llm.ErrStreamIncomplete) {
		t.Fatalf("err = %v, want ErrStreamIncomplete for a stream without message_stop", err)
	}
}

func TestAnthropicStreamMergesUsageCumulatively(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":2000,"cache_creation_input_tokens":300}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":0,"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	)
	response, err := anthropicClient(hts.URL).Stream(context.Background(), anthropicRequest(), nil)
	if err != nil {
		t.Fatal(err)
	}
	usage, ok := llm.ParseUsage(response.Usage)
	if !ok {
		t.Fatalf("usage = %s", response.Usage)
	}
	if usage.PromptTokens != 2400 || usage.CompletionTokens != 9 || usage.CacheReadTokens != 2000 || usage.CacheWriteTokens != 300 {
		t.Fatalf("usage = %+v, want the prompt counts kept while the output count is replaced", usage)
	}
}

func TestAnthropicStreamingError(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":10}}}`,
		`{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`,
	)
	_, err := anthropicClient(hts.URL).Stream(context.Background(), anthropicRequest(), nil)
	if err == nil || !strings.Contains(err.Error(), "overloaded") {
		t.Fatalf("err = %v, want the streamed provider error", err)
	}
}

func sseReply(t *testing.T, chunks ...string) func(http.ResponseWriter, *http.Request) bool {
	t.Helper()
	return func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, chunk := range chunks {
			if _, err := io.WriteString(w, "data: "+chunk+"\n\n"); err != nil {
				return true
			}
		}
		if _, err := io.WriteString(w, "data: [DONE]\n\n"); err != nil {
			return true
		}
		return true
	}
}

func TestStreamDeliversDeltasLive(t *testing.T) {
	gate := make(chan struct{})
	srv, hts := newServer(t)
	srv.handler = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("the test server does not support flushing")
			return true
		}
		if _, err := io.WriteString(w, `data: {"choices":[{"delta":{"reasoning":"think"}}]}`+"\n\n"); err != nil {
			return true
		}
		flusher.Flush()
		<-gate
		if _, err := io.WriteString(w, `data: {"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`+"\n\n"); err != nil {
			return true
		}
		if _, err := io.WriteString(w, "data: [DONE]\n\n"); err != nil {
			return true
		}
		flusher.Flush()
		return true
	}
	client, _ := testClient(t, hts.URL, nil)
	deltas := make(chan llm.Delta, 8)
	type outcome struct {
		response llm.ChatResponse
		err      error
	}
	done := make(chan outcome, 1)
	go func() {
		response, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, func(delta llm.Delta) {
			deltas <- delta
		})
		done <- outcome{response: response, err: err}
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case delta := <-deltas:
		if delta.Reasoning != "think" || delta.Content != "" {
			t.Fatalf("first delta = %+v, want the reasoning fragment", delta)
		}
	case <-timer.C:
		t.Fatal("no delta arrived before the stream finished")
	}
	close(gate)
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.response.Content != "hi" || result.response.Reasoning != "think" || result.response.FinishReason != "stop" {
		t.Fatalf("response = %+v", result.response)
	}
	select {
	case delta := <-deltas:
		if delta.Content != "hi" {
			t.Fatalf("second delta = %+v", delta)
		}
	default:
		t.Fatal("the content delta was not delivered")
	}
}

func TestStreamAccumulatesContentAndReasoningInOrder(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = sseReply(t,
		`{"choices":[{"delta":{"role":"assistant","reasoning":"step one "}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"step two"}}]}`,
		`{"choices":[{"delta":{"content":"Hel"}}]}`,
		`{"choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
	)
	client, _ := testClient(t, hts.URL, nil)
	var deltas []llm.Delta
	req := llm.ChatRequest{Provider: "test", Model: "m", Messages: []llm.Message{{Role: "user", Content: "go"}}}
	response, err := client.Stream(t.Context(), req, func(delta llm.Delta) {
		deltas = append(deltas, delta)
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "Hello" || response.Reasoning != "step one step two" {
		t.Fatalf("response = %+v", response)
	}
	if len(deltas) != 4 {
		t.Fatalf("deltas = %+v", deltas)
	}
	if deltas[0].Reasoning != "step one " || deltas[1].Reasoning != "step two" || deltas[2].Content != "Hel" || deltas[3].Content != "lo" {
		t.Fatalf("deltas = %+v", deltas)
	}
	body := srv.call(0).Body
	if body["stream"] != true {
		t.Fatalf("stream = %v", body["stream"])
	}
	options, ok := body["stream_options"].(map[string]any)
	if !ok || options["include_usage"] != true {
		t.Fatalf("stream_options = %v", body["stream_options"])
	}
	messages, ok := body["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %v", body["messages"])
	}
	for _, raw := range messages {
		message, _ := raw.(map[string]any)
		if _, ok := message["reasoning"]; ok {
			t.Fatalf("a request message must not carry reasoning: %v", message)
		}
		if _, ok := message["reasoning_content"]; ok {
			t.Fatalf("a request message must not carry reasoning_content: %v", message)
		}
	}
}

func TestStreamMergesToolCallFragments(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = sseReply(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"read","arguments":"{\"pa"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"th\":\"a.go\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"grep","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	client, _ := testClient(t, hts.URL, nil)
	response, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
	first := response.ToolCalls[0]
	if first.ID != "call_a" || first.Name != "read" || first.Arguments != `{"path":"a.go"}` {
		t.Fatalf("first tool call = %+v", first)
	}
	second := response.ToolCalls[1]
	if second.ID != "call_b" || second.Name != "grep" || second.Arguments != "{}" {
		t.Fatalf("second tool call = %+v", second)
	}
	if response.FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %q", response.FinishReason)
	}
}

func TestStreamCapturesUsage(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = sseReply(t,
		`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}}`,
	)
	client, _ := testClient(t, hts.URL, nil)
	response, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(response.Usage), `"total_tokens":8`) {
		t.Fatalf("usage = %s", response.Usage)
	}
}

func TestStreamOmitsUsageOptionsWhenDisabled(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = sseReply(t, `{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
	client := compatClient(hts.URL, spec.ProviderOpenAI, &spec.ProviderCompat{
		SupportsUsageInStreaming: boolPtr(false),
	})
	if _, err := client.Stream(t.Context(), llm.ChatRequest{Provider: spec.ProviderOpenAI, Model: "gpt-5"}, nil); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	if body["stream"] != true {
		t.Fatalf("stream = %v", body["stream"])
	}
	if _, ok := body["stream_options"]; ok {
		t.Fatalf("stream_options = %v, want it suppressed by the compat override", body["stream_options"])
	}
}

func TestStreamUsageOptionsGating(t *testing.T) {
	for _, provider := range []string{
		spec.ProviderOpenAI,
		spec.ProviderOpenRouter,
		spec.ProviderDeepSeek,
		"gemini",
		"groq",
	} {
		t.Run(provider, func(t *testing.T) {
			srv, hts := newServer(t)
			srv.handler = sseReply(t, `{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
			client := compatClient(hts.URL, provider, nil)
			if _, err := client.Stream(t.Context(), llm.ChatRequest{Provider: provider, Model: "m"}, nil); err != nil {
				t.Fatal(err)
			}
			options, ok := srv.call(0).Body["stream_options"].(map[string]any)
			if !ok || options["include_usage"] != true {
				t.Fatalf("stream_options = %v, want include_usage on a streaming-capable provider", srv.call(0).Body["stream_options"])
			}
		})
	}
}

func TestStreamUsageIgnoresNullAndKeepsCacheCounts(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = sseReply(t,
		`{"choices":[{"delta":{"content":"ok"}}],"usage":null}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	)
	client, _ := testClient(t, hts.URL, nil)
	response, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := llm.ParseUsage(response.Usage); ok {
		t.Fatalf("usage = %s, want a null usage to stay empty", response.Usage)
	}

	srv.handler = sseReply(t,
		`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":8,"total_tokens":128,"prompt_tokens_details":{"cached_tokens":96}}}`,
	)
	response, err = client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	usage, ok := llm.ParseUsage(response.Usage)
	if !ok {
		t.Fatalf("usage = %s", response.Usage)
	}
	if usage.PromptTokens != 120 || usage.CacheReadTokens != 96 || usage.CompletionTokens != 8 {
		t.Fatalf("usage = %+v, want the streamed cache counts", usage)
	}
}

func TestStreamReportsInStreamErrors(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = sseReply(t,
		`{"choices":[{"delta":{"content":"par"}}]}`,
		`{"error":{"message":"model overloaded","type":"server_error"}}`,
	)
	client, _ := testClient(t, hts.URL, nil)
	delivered := 0
	_, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, func(delta llm.Delta) {
		delivered++
	})
	if !errors.Is(err, llm.ErrProviderError) || !strings.Contains(err.Error(), "model overloaded") {
		t.Fatalf("err = %v", err)
	}
	if delivered != 1 {
		t.Fatalf("deltas = %d, want 1", delivered)
	}
	if srv.count() != 1 {
		t.Fatalf("calls = %d, want no retry after a delta", srv.count())
	}
}

func TestStreamFallsBackToJSONBody(t *testing.T) {
	srv, hts := newServer(t)
	srv.replies = []string{`{"choices":[{"message":{"role":"assistant","content":"hello","reasoning_content":"why"},"finish_reason":"stop"}]}`}
	client, _ := testClient(t, hts.URL, nil)
	var deltas []llm.Delta
	req := llm.ChatRequest{Provider: "test", Model: "m", Messages: []llm.Message{{Role: "user", Content: "go"}}}
	response, err := client.Stream(t.Context(), req, func(delta llm.Delta) {
		deltas = append(deltas, delta)
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "hello" || response.Reasoning != "why" {
		t.Fatalf("response = %+v", response)
	}
	if len(deltas) != 2 || deltas[0].Reasoning != "why" || deltas[1].Content != "hello" {
		t.Fatalf("deltas = %+v", deltas)
	}
}

func TestStreamFallsBackToJSONWithoutAnEventStreamContentType(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, err := io.WriteString(w, `{"choices":[{"message":{"content":"fallback"},"finish_reason":"stop"}]}`); err != nil {
			return true
		}
		return true
	}
	client, _ := testClient(t, hts.URL, nil)
	response, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "fallback" {
		t.Fatalf("content = %q", response.Content)
	}
}

func TestStreamRetriesServerErrorsBeforeAnyDelta(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = func(w http.ResponseWriter, _ *http.Request) bool {
		if srv.count() == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			if _, err := io.WriteString(w, `{"error":{"message":"boom"}}`); err != nil {
				return true
			}
			return true
		}
		return sseReply(t, `{"choices":[{"delta":{"content":"recovered"},"finish_reason":"stop"}]}`)(w, nil)
	}
	client, delays := testClient(t, hts.URL, nil)
	response, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "recovered" {
		t.Fatalf("content = %q", response.Content)
	}
	if srv.count() != 2 {
		t.Fatalf("calls = %d, want 2", srv.count())
	}
	if len(*delays) != 1 || (*delays)[0] <= 0 {
		t.Fatalf("delays = %v", *delays)
	}
}

func TestStreamDoesNotRetryAuthErrors(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{http.StatusUnauthorized, http.StatusOK}
	client, _ := testClient(t, hts.URL, nil)
	_, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if srv.count() != 1 {
		t.Fatalf("calls = %d, want 1", srv.count())
	}
}

func TestStreamValidatesLikeComplete(t *testing.T) {
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: "https://example.test/v1"}},
		Keys:      keys{"test": testKey},
	}
	var nilCtx context.Context
	if _, err := client.Stream(nilCtx, llm.ChatRequest{Provider: "test", Model: "m"}, nil); !errors.Is(err, llm.ErrNilContext) {
		t.Fatalf("nil context err = %v", err)
	}
	if _, err := client.Stream(context.Background(), llm.ChatRequest{Provider: "test", Model: " "}, nil); !errors.Is(err, llm.ErrInvalidRequest) {
		t.Fatalf("empty model err = %v", err)
	}
	if _, err := client.Stream(context.Background(), llm.ChatRequest{Provider: "nope", Model: "m"}, nil); !errors.Is(err, llm.ErrUnknownProvider) {
		t.Fatalf("unknown provider err = %v", err)
	}
}

func TestCompleteParsesReasoning(t *testing.T) {
	srv, hts := newServer(t)
	srv.replies = []string{
		`{"choices":[{"message":{"content":"a","reasoning":"why a"},"finish_reason":"stop"}]}`,
		`{"choices":[{"message":{"content":"b","reasoning_content":"why b"},"finish_reason":"stop"}]}`,
	}
	client, _ := testClient(t, hts.URL, nil)
	for _, want := range []string{"why a", "why b"} {
		response, err := client.Complete(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		if response.Reasoning != want {
			t.Fatalf("reasoning = %q, want %q", response.Reasoning, want)
		}
	}
}
