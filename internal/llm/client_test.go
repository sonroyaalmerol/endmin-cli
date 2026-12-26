package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type recorded struct {
	Method string
	Path   string
	Auth   string
	Header http.Header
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
			Header: r.Header.Clone(),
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

func testClient(t *testing.T, url string, waiter func(context.Context, time.Duration) error) (*llm.Client, *[]time.Duration) {
	t.Helper()
	delays := &[]time.Duration{}
	client := &llm.Client{
		Providers: map[string]spec.Provider{
			"test": {BaseURL: url, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)},
		},
		Keys: testkit.Keys{"test": testkit.TestKey},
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

const authFailurePrefix = "llm: authentication failed: http "

func failedCompletion(t *testing.T, status int, reply string) (error, *server, *testkit.MetricsRecorder) {
	t.Helper()
	srv, hts := newServer(t)
	srv.statuses = []int{status}
	srv.replies = []string{reply}
	rec := &testkit.MetricsRecorder{}
	client, _ := testClient(t, hts.URL, nil)
	client.Metrics = rec
	_, err := client.Complete(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"})
	return err, srv, rec
}

func assertAuthFailure(t *testing.T, err error, status int, message string) {
	t.Helper()
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth so that another account is tried", err)
	}
	var httpError *llm.HTTPError
	if !errors.As(err, &httpError) || httpError.Status != status {
		t.Fatalf("err = %v, want an HTTPError %d behind the auth failure", err, status)
	}
	if err.Error() != message {
		t.Fatalf("message = %q, want %q to name the provider's reason", err.Error(), message)
	}
}

func TestAuthFailuresKeepTheProviderReasonAndStatus(t *testing.T) {
	for _, test := range []struct {
		status int
		reply  string
		want   string
	}{
		{http.StatusUnauthorized, `{"error":{"type":"authentication_error","message":"Invalid API key"}}`, "401: authentication_error: Invalid API key"},
		{http.StatusForbidden, `{"error":{"code":"upgrade_required","type":"permission_error","message":"Upgrade your plan"}}`, "403: upgrade_required: Upgrade your plan"},
	} {
		t.Run(test.want, func(t *testing.T) {
			err, srv, rec := failedCompletion(t, test.status, test.reply)
			assertAuthFailure(t, err, test.status, authFailurePrefix+test.want)
			if srv.count() != 1 {
				t.Fatalf("calls = %d, want 1 because a refused key is not retried", srv.count())
			}
			calls := rec.CallRecords()
			if len(calls) != 1 || calls[0].StatusCode != test.status {
				t.Fatalf("call records = %+v, want one with status %d", calls, test.status)
			}
		})
	}
}

func TestAuthFailureMessagesAreBoundedAndClean(t *testing.T) {
	const limit = 512
	for name, test := range map[string]struct {
		status int
		reply  string
		want   string
	}{
		"flat":                        {http.StatusForbidden, `{"code":"key_revoked","type":"ignored","message":"Revoked"}`, "403: key_revoked: Revoked"},
		"oauth":                       {http.StatusUnauthorized, `{"error":"invalid_token","error_description":"The token expired"}`, "401: invalid_token: The token expired"},
		"numeric code and newlines":   {http.StatusUnauthorized, `{"error":{"code":401,"message":"No\n\n  such   user"}}`, "401: No such user"},
		"code alone":                  {http.StatusForbidden, `{"error":{"code":"forbidden"}}`, "403: forbidden"},
		"plain text":                  {http.StatusForbidden, "access\n  denied", "403: access denied"},
		"refusal code on a 401":       {http.StatusUnauthorized, `{"code":"upstream_refused"}`, "401: upstream_refused"},
		"text at the limit":           {http.StatusUnauthorized, strings.Repeat("x", limit), "401: " + strings.Repeat("x", limit)},
		"text over the limit":         {http.StatusUnauthorized, strings.Repeat("x", limit+1), "401: " + strings.Repeat("x", limit)},
		"JSON message over the limit": {http.StatusUnauthorized, `{"message":"` + strings.Repeat("x", limit+1) + `"}`, "401: " + strings.Repeat("x", limit)},
		"HTML page":                   {http.StatusForbidden, "<html><body>blocked by proxy</body></html>", "403"},
		"empty":                       {http.StatusUnauthorized, "", "401"},
	} {
		t.Run(name, func(t *testing.T) {
			err, _, _ := failedCompletion(t, test.status, test.reply)
			assertAuthFailure(t, err, test.status, authFailurePrefix+test.want)
		})
	}
}

func TestForbiddenRefusalsAreNotAuthFailures(t *testing.T) {
	for _, code := range []string{llm.CodeModelRegionUnavailable, llm.CodeContentPolicyRefused, llm.CodeUpstreamRefused, strings.ToUpper(llm.CodeUpstreamRefused)} {
		t.Run(code, func(t *testing.T) {
			err, srv, _ := failedCompletion(t, http.StatusForbidden, `{"error":{"code":"`+code+`","message":"refused"}}`)
			if errors.Is(err, llm.ErrAuth) {
				t.Fatalf("err = %v, want no ErrAuth because the key was accepted", err)
			}
			var httpError *llm.HTTPError
			if !errors.As(err, &httpError) || httpError.Status != http.StatusForbidden || httpError.ErrorCode() != code {
				t.Fatalf("err = %v, want an HTTPError 403 with code %q", err, code)
			}
			if srv.count() != 1 {
				t.Fatalf("calls = %d, want 1 because a refusal is not retried", srv.count())
			}
		})
	}
}

func TestDecideKeepsTheProviderReasonOfAnAuthFailure(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{http.StatusUnauthorized}
	srv.replies = []string{`{"error":{"code":"expired_key","message":"Expired"}}`}
	client, _ := testClient(t, hts.URL, nil)
	_, err := client.Decide(t.Context(), llm.DecideRequest{Provider: "test", Model: "m"})
	assertAuthFailure(t, err, http.StatusUnauthorized, authFailurePrefix+"401: expired_key: Expired")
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
		Keys:      testkit.Keys{"test": testkit.TestKey, "other": testkit.TestKey},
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

// compatClient builds a client for one provider name with an optional compat
// override block, so a test can pin which wire knobs the resolver emits.
func compatClient(url, name string, compat *spec.ProviderCompat) *llm.Client {
	return &llm.Client{
		Providers: map[string]spec.Provider{
			name: {BaseURL: url, Tools: spec.BoolPtr(true), Compat: compat},
		},
		Keys: testkit.Keys{name: testkit.TestKey},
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
	// The tail is cached by OpenRouter's top-level automatic breakpoint, so no
	// message after the system prompt takes an explicit marker.
	if marked(1) || marked(2) || marked(3) {
		t.Fatalf("only the system prompt takes an explicit marker: %v", messages)
	}
	control, ok := srv.call(0).Body["cache_control"].(map[string]any)
	if !ok || control["type"] != "ephemeral" {
		t.Fatalf("top-level cache_control = %v, want an ephemeral automatic breakpoint", srv.call(0).Body["cache_control"])
	}
}

// TestCompleteCachesTheOpenRouterToolLoopTail guards the tool-loop case: the
// newest messages are tool results, which the automatic breakpoint covers
// without a content part on a tool message.
func TestCompleteCachesTheOpenRouterToolLoopTail(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, spec.ProviderOpenRouter, nil)
	if _, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider:       spec.ProviderOpenRouter,
		Model:          "anthropic/claude-sonnet-4.5",
		CacheRetention: "long",
		Messages: []llm.Message{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: "go"},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read", Arguments: `{}`}}},
			{Role: "tool", ToolCallID: "a", Content: "result"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	control, ok := body["cache_control"].(map[string]any)
	if !ok || control["ttl"] != "1h" {
		t.Fatalf("top-level cache_control = %v, want the long retention on the automatic breakpoint", body["cache_control"])
	}
	messages := body["messages"].([]any)
	if content, ok := messages[3].(map[string]any)["content"].(string); !ok || content != "result" {
		t.Fatalf("tool message = %v, want plain string content", messages[3])
	}
	if _, ok := messages[1].(map[string]any)["content"].(string); !ok {
		t.Fatalf("user message = %v, want plain string content", messages[1])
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

	t.Run("anthropic cache creation tiers and service tier", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"input_tokens": 100,
			"output_tokens": 40,
			"cache_read_input_tokens": 2000,
			"cache_creation_input_tokens": 300,
			"cache_creation": {
				"ephemeral_5m_input_tokens": 250,
				"ephemeral_1h_input_tokens": 50
			},
			"service_tier": "standard"
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		want := llm.Usage{
			PromptTokens:       2400,
			CompletionTokens:   40,
			TotalTokens:        2440,
			CacheReadTokens:    2000,
			CacheWriteTokens:   300,
			CacheWrite5mTokens: 250,
			CacheWrite1hTokens: 50,
			ServiceTier:        "standard",
		}
		if usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})

	t.Run("anthropic cache creation tiers sum into cache writes when the total is omitted", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"input_tokens": 100,
			"output_tokens": 40,
			"cache_read_input_tokens": 2000,
			"cache_creation": {
				"ephemeral_5m_input_tokens": 250,
				"ephemeral_1h_input_tokens": 50
			}
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		want := llm.Usage{
			PromptTokens:       2400,
			CompletionTokens:   40,
			TotalTokens:        2440,
			CacheReadTokens:    2000,
			CacheWriteTokens:   300,
			CacheWrite5mTokens: 250,
			CacheWrite1hTokens: 50,
		}
		if usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})

	t.Run("openai service tier", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"prompt_tokens": 40,
			"completion_tokens": 4,
			"total_tokens": 44,
			"service_tier": "priority"
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		if usage.ServiceTier != "priority" {
			t.Fatalf("ServiceTier = %q, want priority", usage.ServiceTier)
		}
		if usage.CacheWriteTokens != 0 || usage.CacheWrite5mTokens != 0 || usage.CacheWrite1hTokens != 0 {
			t.Fatalf("usage = %+v, want no cache writes without cache_creation", usage)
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
	replies  []string
	stream   []string
	status   int
	statuses []int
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
		index := len(srv.calls) - 1
		reply, status, stream, chunks := srv.reply, srv.status, srv.streamed, srv.stream
		if index < len(srv.replies) {
			reply = srv.replies[index]
		}
		if index < len(srv.statuses) {
			status = srv.statuses[index]
		}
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
		Keys: testkit.Keys{"anthropic": testkit.TestKey},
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
			Description: prompt.Content("Read a file"),
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		MaxTokens: 256,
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

func TestAnthropicOAuthTokenIsShapedAsClaudeCode(t *testing.T) {
	t.Setenv("ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION", "2.1.323")
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	client.Keys = testkit.Keys{"anthropic": "sk-ant-oat01-abc"}
	req := anthropicRequest()
	req.Messages = []llm.Message{
		{Role: "system", Content: "be brief"},
		{Role: "user", Content: "Please inspect the repository."},
	}
	if _, err := client.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	call := srv.call(0)
	if call.Authorization != "Bearer sk-ant-oat01-abc" || call.APIKey != "" {
		t.Fatalf("auth = %q / x-api-key %q, want Bearer with no x-api-key", call.Authorization, call.APIKey)
	}
	if got := call.RequestHeaders.Get("User-Agent"); got != "claude-cli/2.1.323" {
		t.Fatalf("User-Agent = %q, want claude-cli/2.1.323", got)
	}
	if got := call.RequestHeaders.Get("x-app"); got != "cli" {
		t.Fatalf("x-app = %q, want cli", got)
	}
	if got := call.RequestHeaders.Get("anthropic-beta"); got != "claude-code-20250219,oauth-2025-04-20" {
		t.Fatalf("anthropic-beta = %q, want base OAuth betas without a long cache request", got)
	}
	system, ok := call.Body["system"].([]any)
	if !ok || len(system) != 3 {
		t.Fatalf("system = %v, want billing, identity and the real system block", call.Body["system"])
	}
	first, second, third := system[0].(map[string]any), system[1].(map[string]any), system[2].(map[string]any)
	if first["text"] != "x-anthropic-billing-header: cc_version=2.1.323.01b; cc_entrypoint=sdk-cli; cch=28739;" {
		t.Fatalf("first system block = %v, want the billing header", first)
	}
	if second["text"] != "You are Claude Code, Anthropic's official CLI for Claude." {
		t.Fatalf("second system block = %v, want the identity prompt", second)
	}
	if third["text"] != "be brief" {
		t.Fatalf("third system block = %v, want the real system prompt", third)
	}
	if first["cache_control"] != nil || second["cache_control"] != nil {
		t.Fatalf("injected blocks carry cache_control: %v / %v", first, second)
	}
	if control, ok := third["cache_control"].(map[string]any); !ok || control["type"] != "ephemeral" {
		t.Fatalf("real system block = %v, want the cache marker", third)
	}
}

func TestAnthropicOAuthTokenWithLongCacheJoinsBeta(t *testing.T) {
	t.Setenv("ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION", "2.1.323")
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	client.Keys = testkit.Keys{"anthropic": "sk-ant-oat01-abc"}
	req := anthropicRequest()
	req.CacheRetention = "long"
	if _, err := client.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	want := "claude-code-20250219,oauth-2025-04-20,extended-cache-ttl-2025-04-11"
	if got := srv.call(0).RequestHeaders.Get("anthropic-beta"); got != want {
		t.Fatalf("anthropic-beta = %q, want %q", got, want)
	}
}

func TestAnthropicAPIKeyStaysOnXAPIKey(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), anthropicRequest()); err != nil {
		t.Fatal(err)
	}
	call := srv.call(0)
	if call.APIKey != testkit.TestKey || call.Authorization != "" {
		t.Fatalf("auth = x-api-key %q / %q, want the API key and no Bearer", call.APIKey, call.Authorization)
	}
	if got := call.RequestHeaders.Get("x-app"); got != "" {
		t.Fatalf("x-app = %q, want no OAuth shaping on an API key", got)
	}
}

func claudeCodeVersionRejection(floor string) string {
	return `{"type":"error","error":{"type":"invalid_request_error","message":"Claude Code 2.1.260 does not support this model; version ` + floor + ` or newer is required.","details":{"error_code":"claude_code_version_too_old"}},"request_id":"req_1"}`
}

var versionRecoverySeq atomic.Int64

// nextRequiredFloor returns a floor above any earlier test's floor, because
// the learned version floor is process-wide and only ever rises.
func nextRequiredFloor() string {
	return fmt.Sprintf("999.0.%d", versionRecoverySeq.Add(1))
}

// anthropicOAuthRecoveryClient returns a client with an OAuth Anthropic key
// that records waits and metrics while draining the version override env vars.
func anthropicOAuthRecoveryClient(t *testing.T, url, key string) (*llm.Client, *[]time.Duration, *testkit.MetricsRecorder) {
	t.Helper()
	t.Setenv("ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION", "")
	t.Setenv("PI_ANTHROPIC_AUTH_CLAUDE_CODE_VERSION", "")
	waits := &[]time.Duration{}
	rec := &testkit.MetricsRecorder{}
	client := anthropicClient(url)
	client.Keys = testkit.Keys{"anthropic": key}
	client.Wait = func(_ context.Context, delay time.Duration) error {
		*waits = append(*waits, delay)
		return nil
	}
	client.Metrics = rec
	return client, waits, rec
}

func TestAnthropicOAuthVersionRejectionRetriesImmediately(t *testing.T) {
	floor := nextRequiredFloor()
	srv, hts := newAnthropicServer(t)
	srv.statuses = []int{http.StatusBadRequest, http.StatusOK}
	srv.replies = []string{
		claudeCodeVersionRejection(floor),
		`{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`,
	}
	client, waits, rec := anthropicOAuthRecoveryClient(t, hts.URL, "sk-ant-oat01-abc")
	response, err := client.Complete(context.Background(), anthropicRequest())
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "ok" || srv.count() != 2 {
		t.Fatalf("content = %q after %d calls, want ok after a single version recovery", response.Content, srv.count())
	}
	if got := srv.call(1).RequestHeaders.Get("User-Agent"); got != "claude-cli/"+floor {
		t.Fatalf("second User-Agent = %q, want claude-cli/%s learnt from the refusal", got, floor)
	}
	system, ok := srv.call(1).Body["system"].([]any)
	if !ok || len(system) == 0 {
		t.Fatalf("second system = %v, want the injected blocks", srv.call(1).Body["system"])
	}
	first, _ := system[0].(map[string]any)
	billing, _ := first["text"].(string)
	if !strings.HasPrefix(billing, "x-anthropic-billing-header: cc_version="+floor+".") {
		t.Fatalf("second billing header = %q, want cc_version=%s.<suffix>", billing, floor)
	}
	if len(*waits) != 0 {
		t.Fatalf("waits = %v, want no backoff before the version recovery", *waits)
	}
	if retries := rec.RetryRecords(); len(retries) != 0 {
		t.Fatalf("retry metrics = %+v, want none for the immediate version recovery", retries)
	}
}

func TestAnthropicOAuthSecondVersionRejectionReturnsHint(t *testing.T) {
	floor := nextRequiredFloor()
	srv, hts := newAnthropicServer(t)
	srv.statuses = []int{http.StatusBadRequest, http.StatusBadRequest}
	srv.replies = []string{claudeCodeVersionRejection(floor), claudeCodeVersionRejection(floor)}
	client, waits, rec := anthropicOAuthRecoveryClient(t, hts.URL, "sk-ant-oat01-abc")
	_, err := client.Complete(context.Background(), anthropicRequest())
	if err == nil || !strings.Contains(err.Error(), "ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION") {
		t.Fatalf("err = %v, want a hint naming ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION", err)
	}
	var httpErr *llm.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want the refusal HTTPError 400 still reachable", err)
	}
	if srv.count() != 2 {
		t.Fatalf("calls = %d, want 2: only one version recovery is attempted", srv.count())
	}
	if len(*waits) != 0 || len(rec.RetryRecords()) != 0 {
		t.Fatalf("waits = %v / retries = %+v, want none", *waits, rec.RetryRecords())
	}
}

func TestAnthropicAPIKeyVersionRejectionDoesNotRetry(t *testing.T) {
	floor := nextRequiredFloor()
	srv, hts := newAnthropicServer(t)
	srv.statuses = []int{http.StatusBadRequest, http.StatusOK}
	srv.replies = []string{claudeCodeVersionRejection(floor)}
	client, waits, rec := anthropicOAuthRecoveryClient(t, hts.URL, testkit.TestKey)
	_, err := client.Complete(context.Background(), anthropicRequest())
	var httpErr *llm.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want the raw HTTPError 400 for an API key", err)
	}
	if strings.Contains(err.Error(), "ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION") {
		t.Fatalf("err = %v, want no OAuth version hint on an API key", err)
	}
	if srv.count() != 1 {
		t.Fatalf("calls = %d, want 1: an API key request must not recover a Claude Code version", srv.count())
	}
	if len(*waits) != 0 || len(rec.RetryRecords()) != 0 {
		t.Fatalf("waits = %v / retries = %+v, want none", *waits, rec.RetryRecords())
	}
}

func TestAnthropicOAuthUnrelatedBadRequestDoesNotRetry(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.statuses = []int{http.StatusBadRequest, http.StatusOK}
	srv.replies = []string{`{"type":"error","error":{"type":"invalid_request_error","message":"model not found"}}`}
	client, waits, rec := anthropicOAuthRecoveryClient(t, hts.URL, "sk-ant-oat01-abc")
	_, err := client.Complete(context.Background(), anthropicRequest())
	var httpErr *llm.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want the raw HTTPError 400", err)
	}
	if srv.count() != 1 {
		t.Fatalf("calls = %d, want 1: a non-version 400 must not retry", srv.count())
	}
	if len(*waits) != 0 || len(rec.RetryRecords()) != 0 {
		t.Fatalf("waits = %v / retries = %+v, want none", *waits, rec.RetryRecords())
	}
}

func TestAnthropicOAuthStreamVersionRejectionRetriesImmediately(t *testing.T) {
	floor := nextRequiredFloor()
	srv, hts := newAnthropicServer(t)
	srv.statuses = []int{http.StatusBadRequest, http.StatusOK}
	srv.replies = []string{
		claudeCodeVersionRejection(floor),
		`{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`,
	}
	client, waits, rec := anthropicOAuthRecoveryClient(t, hts.URL, "sk-ant-oat01-abc")
	response, err := client.Stream(context.Background(), anthropicRequest(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "ok" || srv.count() != 2 {
		t.Fatalf("content = %q after %d calls, want ok after a single version recovery", response.Content, srv.count())
	}
	if got := srv.call(1).RequestHeaders.Get("User-Agent"); got != "claude-cli/"+floor {
		t.Fatalf("second User-Agent = %q, want claude-cli/%s learnt from the refusal", got, floor)
	}
	system, ok := srv.call(1).Body["system"].([]any)
	if !ok || len(system) == 0 {
		t.Fatalf("second system = %v, want the injected blocks", srv.call(1).Body["system"])
	}
	first, _ := system[0].(map[string]any)
	billing, _ := first["text"].(string)
	if !strings.HasPrefix(billing, "x-anthropic-billing-header: cc_version="+floor+".") {
		t.Fatalf("second billing header = %q, want cc_version=%s.<suffix>", billing, floor)
	}
	if len(*waits) != 0 {
		t.Fatalf("waits = %v, want no backoff before the version recovery", *waits)
	}
	if retries := rec.RetryRecords(); len(retries) != 0 {
		t.Fatalf("retry metrics = %+v, want none for the immediate version recovery", retries)
	}
}

func TestAnthropicOAuthStreamSecondVersionRejectionReturnsHint(t *testing.T) {
	floor := nextRequiredFloor()
	srv, hts := newAnthropicServer(t)
	srv.statuses = []int{http.StatusBadRequest, http.StatusBadRequest}
	srv.replies = []string{claudeCodeVersionRejection(floor), claudeCodeVersionRejection(floor)}
	client, waits, rec := anthropicOAuthRecoveryClient(t, hts.URL, "sk-ant-oat01-abc")
	_, err := client.Stream(context.Background(), anthropicRequest(), nil)
	if err == nil || !strings.Contains(err.Error(), "ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION") {
		t.Fatalf("err = %v, want a hint naming ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION", err)
	}
	if srv.count() != 2 {
		t.Fatalf("calls = %d, want 2: only one version recovery is attempted", srv.count())
	}
	if len(*waits) != 0 || len(rec.RetryRecords()) != 0 {
		t.Fatalf("waits = %v / retries = %+v, want none", *waits, rec.RetryRecords())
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
	for _, effort := range []string{"", "off"} {
		req := anthropicRequest()
		req.ReasoningEffort = effort
		if _, err := client.Complete(context.Background(), req); err != nil {
			t.Fatalf("%q: %v", effort, err)
		}
		if _, ok := srv.call(srv.count() - 1).Body["thinking"]; ok {
			t.Fatalf("%q sent a thinking config: %v", effort, srv.call(srv.count() - 1).Body["thinking"])
		}
	}
	req := anthropicRequest()
	req.ReasoningEffort = "none"
	if _, err := client.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if thinking, _ := srv.call(srv.count() - 1).Body["thinking"].(map[string]any); thinking["type"] != "disabled" {
		t.Fatalf("none sent thinking %v, want it disabled", thinking)
	}
}

func TestAnthropicCacheBreakpointsFollowTheConversationTail(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.CacheRetention = "short"
	req.Messages = []llm.Message{
		{Role: "system", Content: "be brief"},
		{Role: "system", Content: "and exact"},
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "a", Content: "first"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "b", Name: "read", Arguments: `{"path":"b.go"}`}, {ID: "c", Name: "read", Arguments: `{"path":"c.go"}`}}},
		{Role: "tool", ToolCallID: "b", Content: "second"},
		{Role: "tool", ToolCallID: "c", Content: "third"},
	}
	req.Tools = append(req.Tools, llm.ToolSpec{
		Name:        "write",
		Description: prompt.Content("Write a file"),
		Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
	})
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	has := func(raw any) bool {
		_, ok := raw.(map[string]any)["cache_control"].(map[string]any)
		return ok
	}
	system := body["system"].([]any)
	if !has(system[len(system)-1]) {
		t.Fatalf("last system block = %v, want the prefix breakpoint", system[len(system)-1])
	}
	// Tools render before the system prompt, so the system marker covers them.
	for _, raw := range body["tools"].([]any) {
		if has(raw) {
			t.Fatalf("tool %v carries a breakpoint the system marker already covers", raw)
		}
	}
	type position struct{ message, block int }
	var marked []position
	messages := body["messages"].([]any)
	for i, raw := range messages {
		for j, block := range raw.(map[string]any)["content"].([]any) {
			if has(block) {
				marked = append(marked, position{i, j})
			}
		}
	}
	// Messages: user "go", assistant a, user [result a], assistant b+c,
	// user [result b, result c]. The newest block writes this turn's entry and
	// the previous user turn is where the last request wrote its entry.
	want := []position{{2, 0}, {4, 1}}
	if !slices.Equal(marked, want) {
		t.Fatalf("message breakpoints = %v, want %v", marked, want)
	}
	if got := len(marked) + 1; got > 4 {
		t.Fatalf("cache breakpoints = %d, want at most 4", got)
	}
}

func TestAnthropicCacheMarksTheToolsWithoutASystemPrompt(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.CacheRetention = "short"
	req.Messages = []llm.Message{{Role: "user", Content: "go"}}
	req.Tools = append(req.Tools, llm.ToolSpec{Name: "write", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)})
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	tools := body["tools"].([]any)
	if _, ok := tools[len(tools)-1].(map[string]any)["cache_control"].(map[string]any); !ok {
		t.Fatalf("last tool = %v, want the prefix breakpoint when there is no system prompt", tools[len(tools)-1])
	}
	content := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if _, ok := content[len(content)-1].(map[string]any)["cache_control"].(map[string]any); !ok {
		t.Fatalf("only user block = %v, want the tail breakpoint", content[len(content)-1])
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

func TestAnthropicStreamKeepsCacheCreationTiersAcrossUsageChunks(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":2000,"cache_creation":{"ephemeral_5m_input_tokens":250,"ephemeral_1h_input_tokens":50}}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0}}}`,
		`{"type":"message_stop"}`,
	)
	rec := &testkit.MetricsRecorder{}
	client := anthropicClient(hts.URL)
	client.Metrics = rec
	response, err := client.Stream(context.Background(), anthropicRequest(), nil)
	if err != nil {
		t.Fatal(err)
	}
	usage, ok := llm.ParseUsage(response.Usage)
	if !ok {
		t.Fatalf("usage = %s", response.Usage)
	}
	if usage.PromptTokens != 2400 || usage.CacheWriteTokens != 300 || usage.CacheWrite5mTokens != 250 || usage.CacheWrite1hTokens != 50 {
		t.Fatalf("usage = %+v, want the 5m/1h tiers kept while message_delta repeats zeros", usage)
	}
	calls := rec.CallRecords()
	if len(calls) != 1 {
		t.Fatalf("recorded calls = %d, want 1", len(calls))
	}
	if calls[0].CacheWrite5mTokens != 250 || calls[0].CacheWrite1hTokens != 50 || calls[0].CacheWriteTokens != 300 || calls[0].PromptTokens != 2400 {
		t.Fatalf("recorded call = %+v, want the cache tier counts", calls[0])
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
	srv.replies = []string{`{"error":{"code":"expired_key","message":"Expired"}}`}
	client, _ := testClient(t, hts.URL, nil)
	_, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	assertAuthFailure(t, err, http.StatusUnauthorized, authFailurePrefix+"401: expired_key: Expired")
	if srv.count() != 1 {
		t.Fatalf("calls = %d, want 1", srv.count())
	}
}

func TestStreamValidatesLikeComplete(t *testing.T) {
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: "https://example.test/v1"}},
		Keys:      testkit.Keys{"test": testkit.TestKey},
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

func TestCompleteRecordsCallAndRetryMetrics(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{http.StatusTooManyRequests, http.StatusOK}
	srv.headers = []http.Header{{"Retry-After": {"3"}}, nil}
	srv.replies = []string{"", `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":8,"total_tokens":128,"prompt_tokens_details":{"cached_tokens":64},"service_tier":"standard"}}`}
	// Windows clocks may not tell apart times closer than a few milliseconds.
	srv.handler = func(http.ResponseWriter, *http.Request) bool {
		time.Sleep(20 * time.Millisecond)
		return false
	}
	rec := &testkit.MetricsRecorder{}
	client, _ := testClient(t, hts.URL, nil)
	client.Metrics = rec
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	retries := rec.RetryRecords()
	if len(retries) != 1 {
		t.Fatalf("retry records = %d, want 1", len(retries))
	}
	if retries[0].Reason != "rate_limit_429" || retries[0].Attempt != 1 || retries[0].StatusCode != 429 || retries[0].WaitDuration != 3*time.Second {
		t.Fatalf("retry record = %+v, want one rate-limited retry after the Retry-After wait", retries[0])
	}
	calls := rec.CallRecords()
	if len(calls) != 1 {
		t.Fatalf("call records = %d, want exactly one per Complete", len(calls))
	}
	call := calls[0]
	if call.Provider != "test" || call.RequestModel != "m" || call.FinishReason != "stop" || call.ServiceTier != "standard" {
		t.Fatalf("call record = %+v, want provider, model, finish reason and service tier", call)
	}
	if call.PromptTokens != 120 || call.CompletionTokens != 8 || call.CacheReadTokens != 64 {
		t.Fatalf("call record = %+v, want the parsed usage counts", call)
	}
	if call.Duration <= 0 || call.TTFT != 0 {
		t.Fatalf("call record = %+v, want a positive duration and no TTFT for a non-streaming call", call)
	}
	if call.Error != "" || call.WastedTokens != 0 {
		t.Fatalf("call record = %+v, want no error or wasted tokens", call)
	}
}

func TestCompleteRecordsWastedTokensAndErrorOnFailure(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{http.StatusInternalServerError, http.StatusInternalServerError, http.StatusInternalServerError, http.StatusInternalServerError}
	rec := &testkit.MetricsRecorder{}
	client, _ := testClient(t, hts.URL, nil)
	client.Metrics = rec
	_, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m", Messages: []llm.Message{{Role: "user", Content: strings.Repeat("x", 400)}}})
	if err == nil {
		t.Fatal("Complete succeeded on a server that always fails")
	}
	retries := rec.RetryRecords()
	if len(retries) != 3 {
		t.Fatalf("retry records = %d, want 3", len(retries))
	}
	if retries[0].Reason != "server_5xx" || retries[0].StatusCode != 500 {
		t.Fatalf("retry record = %+v, want server_5xx with status 500", retries[0])
	}
	calls := rec.CallRecords()
	if len(calls) != 1 {
		t.Fatalf("call records = %d, want exactly one failed call record", len(calls))
	}
	call := calls[0]
	if call.Error == "" {
		t.Fatalf("call record = %+v, want the error text", call)
	}
	if call.StatusCode != http.StatusInternalServerError {
		t.Fatalf("call record StatusCode = %d, want %d from the HTTP response", call.StatusCode, http.StatusInternalServerError)
	}
	// The request body is a little over 400 bytes, so the estimate is positive.
	if call.WastedTokens <= 0 {
		t.Fatalf("WastedTokens = %d, want the request body estimated at four bytes per token", call.WastedTokens)
	}
}

func TestStreamRecordsFailedCallWithTTFTAfterADelta(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = func(w http.ResponseWriter, _ *http.Request) bool {
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if _, err := io.WriteString(w, `data: {"choices":[{"delta":{"content":"half"}}]}`+"\n\n"); err != nil {
			return true
		}
		w.(http.Flusher).Flush()
		// Returning without a terminal marker truncates the stream, which the
		// client reports once the delta has already reached the caller.
		return true
	}
	rec := &testkit.MetricsRecorder{}
	client, _ := testClient(t, hts.URL, nil)
	client.Metrics = rec
	_, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err == nil {
		t.Fatal("Stream accepted a truncated stream")
	}
	calls := rec.CallRecords()
	if len(calls) != 1 {
		t.Fatalf("call records = %d, want exactly one stream call record", len(calls))
	}
	if calls[0].Error == "" {
		t.Fatalf("call record = %+v, want the failure error", calls[0])
	}
	if calls[0].TTFT <= 0 {
		t.Fatalf("TTFT = %v, want the first delta's latency even with no onDelta callback", calls[0].TTFT)
	}
	if calls[0].WastedTokens <= 0 {
		t.Fatalf("WastedTokens = %d, want the failed request's tokens charged", calls[0].WastedTokens)
	}
}

// idleThenStreamDoer returns an event stream that fails with ErrStreamIdle on
// the first attempt and a complete stream on the second.
type idleThenStreamDoer struct {
	calls int
}

func (d *idleThenStreamDoer) Do(*http.Request) (*http.Response, error) {
	d.calls++
	var body io.ReadCloser = &errReader{err: llm.ErrStreamIdle}
	if d.calls > 1 {
		body = io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: body}, nil
}

type errReader struct{ err error }

func (r *errReader) Read([]byte) (int, error) { return 0, r.err }
func (r *errReader) Close() error             { return nil }

func TestStreamRecordsStreamIdleRetry(t *testing.T) {
	rec := &testkit.MetricsRecorder{}
	client, _ := testClient(t, "https://example.test/v1", nil)
	client.Doer = &idleThenStreamDoer{}
	client.Metrics = rec
	if _, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil); err != nil {
		t.Fatal(err)
	}
	retries := rec.RetryRecords()
	if len(retries) != 1 {
		t.Fatalf("retry records = %d, want 1", len(retries))
	}
	if retries[0].Reason != "stream_idle" || retries[0].Attempt != 1 {
		t.Fatalf("retry record = %+v, want a stream_idle retry on the first attempt", retries[0])
	}
	if calls := rec.CallRecords(); len(calls) != 1 {
		t.Fatalf("call records = %d, want one record for the whole Stream", len(calls))
	}
}

func TestStreamRecordsSuccessfulCallWithTTFT(t *testing.T) {
	srv, hts := newServer(t)
	reply := sseReply(t,
		`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}`,
	)
	// Windows clocks may not tell apart times closer than a few milliseconds.
	srv.handler = func(w http.ResponseWriter, r *http.Request) bool {
		time.Sleep(20 * time.Millisecond)
		return reply(w, r)
	}
	rec := &testkit.MetricsRecorder{}
	client, _ := testClient(t, hts.URL, nil)
	client.Metrics = rec
	if _, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil); err != nil {
		t.Fatal(err)
	}
	calls := rec.CallRecords()
	if len(calls) != 1 {
		t.Fatalf("call records = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.TTFT <= 0 || call.Duration < call.TTFT {
		t.Fatalf("record = %+v, want a positive TTFT not longer than the call duration", call)
	}
	if call.PromptTokens != 7 || call.CompletionTokens != 2 || call.FinishReason != "stop" {
		t.Fatalf("record = %+v, want the streamed usage and finish reason", call)
	}
}

// OpenCode Go routes by conversation, and refuses a request that does not say
// which it is part of.
func TestOpenCodeGoIsToldTheConversation(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, spec.ProviderOpenCodeGo, nil)
	turn := func(messages ...llm.Message) string {
		t.Helper()
		if _, err := client.Complete(t.Context(), llm.ChatRequest{Provider: spec.ProviderOpenCodeGo, Model: "deepseek", Messages: messages}); err != nil {
			t.Fatal(err)
		}
		return srv.call(len(srv.calls) - 1).Header.Get("x-opencode-session")
	}
	system, task := llm.Message{Role: "system", Content: "be brief"}, llm.Message{Role: "user", Content: "fix it"}
	first := turn(system, task)
	if first == "" || turn(system, task, llm.Message{Role: "assistant", Content: "done"}, llm.Message{Role: "user", Content: "thanks"}) != first {
		t.Fatalf("the conversation changed its name: %q", first)
	}
	if turn(system, llm.Message{Role: "user", Content: "something else"}) == first {
		t.Fatal("two conversations have one name")
	}
	if _, err := client.Complete(t.Context(), llm.ChatRequest{Provider: spec.ProviderOpenCodeGo, Model: "deepseek", CacheKey: "session-1", Messages: []llm.Message{task}}); err != nil {
		t.Fatal(err)
	}
	if got := srv.call(len(srv.calls) - 1).Header.Get("x-opencode-session"); got != "session-1" {
		t.Fatalf("header = %q", got)
	}
}

const (
	commandCodeSessionHeader = "CommandCode-Session-Id"
	commandCodeSession       = "session-1"
	commandCodeClaude        = "claude-sonnet-4-5"
	commandCodeDeepSeek      = "deepseek/deepseek-v4.1-flash"
)

func commandCodeRequest(provider, model string) llm.ChatRequest {
	return llm.ChatRequest{Provider: provider, Model: model, CacheKey: commandCodeSession, Messages: []llm.Message{{Role: "user", Content: "go"}}}
}

type loopbackDoer struct{ host string }

func (d loopbackDoer) Do(r *http.Request) (*http.Response, error) {
	r.URL.Scheme, r.URL.Host = "http", d.host
	return http.DefaultClient.Do(r)
}

func assertCommandCodeMessagesCall(t *testing.T, call anthropicCall, path string) {
	t.Helper()
	if call.Path != path {
		t.Fatalf("path = %q, want %q because Command Code serves this request in the Messages dialect", call.Path, path)
	}
	if call.APIKey != testkit.TestKey || call.Version == "" || call.Authorization != "" {
		t.Fatalf("headers = %v, want x-api-key and anthropic-version without Authorization", call.RequestHeaders)
	}
	if got := call.RequestHeaders.Get(commandCodeSessionHeader); got != commandCodeSession {
		t.Fatalf("%s = %q, want the conversation %q", commandCodeSessionHeader, got, commandCodeSession)
	}
}

func TestCommandCodeCompletesClaudeModelsOnMessages(t *testing.T) {
	for _, model := range []string{commandCodeClaude, "anthropic/" + commandCodeClaude} {
		t.Run(model, func(t *testing.T) {
			srv, hts := newAnthropicServer(t)
			client := compatClient(hts.URL, spec.ProviderCommandCode, nil)
			response, err := client.Complete(t.Context(), commandCodeRequest(spec.ProviderCommandCode, model))
			if err != nil {
				t.Fatal(err)
			}
			if response.Content != "ok" {
				t.Fatalf("content = %q, want the decoded Messages reply", response.Content)
			}
			assertCommandCodeMessagesCall(t, srv.call(0), llm.AnthropicMessagesPath)
		})
	}
}

func TestCommandCodeStreamsClaudeModelsOnMessages(t *testing.T) {
	for _, model := range []string{commandCodeClaude, "anthropic/" + commandCodeClaude} {
		t.Run(model, func(t *testing.T) {
			srv, hts := newAnthropicServer(t)
			srv.streamed = true
			srv.stream = anthropicSSE(
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
				`{"type":"message_stop"}`,
			)
			client := compatClient(hts.URL, spec.ProviderCommandCode, nil)
			response, err := client.Stream(t.Context(), commandCodeRequest(spec.ProviderCommandCode, model), nil)
			if err != nil {
				t.Fatal(err)
			}
			if response.Content != "ok" {
				t.Fatalf("content = %q, want the decoded Messages stream", response.Content)
			}
			assertCommandCodeMessagesCall(t, srv.call(0), llm.AnthropicMessagesPath)
		})
	}
}

func TestCommandCodeKeepsOtherModelsOnChatCompletions(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, spec.ProviderCommandCode, nil)
	if _, err := client.Complete(t.Context(), commandCodeRequest(spec.ProviderCommandCode, commandCodeDeepSeek)); err != nil {
		t.Fatal(err)
	}
	call := srv.call(0)
	if call.Path != llm.ChatCompletionsPath {
		t.Fatalf("path = %q, want %q for a model that is not Claude", call.Path, llm.ChatCompletionsPath)
	}
	if call.Auth != "Bearer "+testkit.TestKey {
		t.Fatal("want the key sent as a bearer token")
	}
	if got := call.Header.Get(commandCodeSessionHeader); got != commandCodeSession {
		t.Fatalf("%s = %q, want the conversation %q", commandCodeSessionHeader, got, commandCodeSession)
	}
}

func TestCommandCodeHostUnderAnotherNameRoutesClaudeToMessages(t *testing.T) {
	builtin, ok := spec.LookupProvider(nil, spec.ProviderCommandCode)
	if !ok {
		t.Fatal("want a builtin Command Code provider")
	}
	srv, hts := newAnthropicServer(t)
	client := compatClient(builtin.BaseURL, "proxy", nil)
	client.Doer = loopbackDoer{host: hts.Listener.Addr().String()}
	if _, err := client.Complete(t.Context(), commandCodeRequest("proxy", commandCodeClaude)); err != nil {
		t.Fatal(err)
	}
	assertCommandCodeMessagesCall(t, srv.call(0), "/provider/v1"+llm.AnthropicMessagesPath)
}

func TestCommandCodeExplicitMessagesDialectIsToldTheConversation(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := compatClient(hts.URL, spec.ProviderCommandCode, nil)
	client.Providers[spec.ProviderCommandCode] = spec.Provider{BaseURL: hts.URL, API: spec.DialectAnthropicMessages}
	if _, err := client.Complete(t.Context(), commandCodeRequest(spec.ProviderCommandCode, commandCodeDeepSeek)); err != nil {
		t.Fatal(err)
	}
	assertCommandCodeMessagesCall(t, srv.call(0), llm.AnthropicMessagesPath)
}

func TestCommandCodeIsToldTheConversation(t *testing.T) {
	srv, hts := newServer(t)
	client := compatClient(hts.URL, spec.ProviderCommandCode, nil)
	turn := func(messages ...llm.Message) string {
		t.Helper()
		if _, err := client.Complete(t.Context(), llm.ChatRequest{Provider: spec.ProviderCommandCode, Model: "m", Messages: messages}); err != nil {
			t.Fatal(err)
		}
		return srv.call(len(srv.calls) - 1).Header.Get(commandCodeSessionHeader)
	}
	system, task := llm.Message{Role: "system", Content: "be brief"}, llm.Message{Role: "user", Content: "fix it"}
	first := turn(system, task)
	if first == "" || turn(system, task, llm.Message{Role: "assistant", Content: "done"}, llm.Message{Role: "user", Content: "thanks"}) != first {
		t.Fatalf("the conversation changed its session ID: %q", first)
	}
	if turn(system, llm.Message{Role: "user", Content: "something else"}) == first {
		t.Fatal("two conversations share one session ID")
	}
}

// DeepSeek's thinking mode refuses tool calls it cannot match to its own
// output unless each assistant message carries its reasoning_content.
func TestDeepSeekGetsReasoningBack(t *testing.T) {
	srv, hts := newServer(t)
	srv.replies = []string{`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`}
	client, _ := testClient(t, hts.URL, nil)
	client.Providers["deepseek"] = spec.Provider{BaseURL: hts.URL, Tools: spec.BoolPtr(true)}
	client.Keys = testkit.Keys{"test": testkit.TestKey, "deepseek": testkit.TestKey}
	history := []llm.Message{
		{Role: "user", Content: "list ."},
		{Role: "assistant", Reasoning: "I should list it.", ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "ls", Arguments: `{"path":"."}`}}},
		{Role: "tool", ToolCallID: "call_1", Content: "a.txt"},
		{Role: "assistant", Content: "One file."},
		{Role: "user", Content: "thanks"},
	}
	for _, provider := range []string{"deepseek", "test"} {
		if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: provider, Model: "m", Messages: history}); err != nil {
			t.Fatal(provider, err)
		}
	}
	for i, want := range []map[int]any{{1: "I should list it.", 3: ""}, {}} {
		messages := srv.calls[i].Body["messages"].([]any)
		for j, m := range messages {
			got, sent := m.(map[string]any)["reasoning_content"]
			if value, wanted := want[j]; sent != wanted || sent && got != value {
				t.Errorf("request %d message %d reasoning_content = %v (sent %v), want %v (sent %v)", i, j, got, sent, value, wanted)
			}
		}
	}
}

func TestResetInReadsTheNoticeDelay(t *testing.T) {
	notice := "⚠ 5-hour third-party usage limit reached. Resets in 4h20m21s."
	if got, want := llm.ResetIn(notice), 4*time.Hour+20*time.Minute+21*time.Second; got != want {
		t.Fatalf("ResetIn(%q) = %v, want %v", notice, got, want)
	}
	if got := llm.ResetIn("quota exceeded"); got != 0 {
		t.Fatalf("ResetIn(\"quota exceeded\") = %v, want 0", got)
	}
}

func TestALongRateLimitResetDoesNotRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header http.Header
		body   string
	}{
		{"retry-after", http.Header{"Retry-After": {"3600"}}, `{"error":{"message":"too many requests"}}`},
		{"reset notice", nil, `{"error":{"message":"too many requests. Resets in 89h11m39s"}}`},
	} {
		for _, stream := range []bool{false, true} {
			srv, hts := newServer(t)
			srv.statuses = []int{429}
			srv.replies = []string{tc.body}
			srv.headers = []http.Header{tc.header}
			client, delays := testClient(t, hts.URL, nil)
			req := llm.ChatRequest{Provider: "test", Model: "m"}
			var err error
			if stream {
				_, err = client.Stream(t.Context(), req, nil)
			} else {
				_, err = client.Complete(t.Context(), req)
			}
			var failure *llm.HTTPError
			if !errors.As(err, &failure) || srv.count() != 1 || len(*delays) != 0 {
				t.Fatalf("%s stream=%v err=%v calls=%d delays=%v", tc.name, stream, err, srv.count(), *delays)
			}
		}
	}
}

func TestAQuotaNoticeDoesNotRetry(t *testing.T) {
	for _, notice := range []string{"Individual quota reached", "third-party quota reached", "insufficient balance", "weekly limit reached"} {
		srv, hts := newServer(t)
		srv.statuses = []int{429}
		srv.replies = []string{fmt.Sprintf(`{"error":{"message":%q}}`, notice)}
		client, delays := testClient(t, hts.URL, nil)
		if _, err := client.Complete(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}); err == nil {
			t.Fatalf("%s: Complete succeeded, want the quota failure", notice)
		}
		if srv.count() != 1 || len(*delays) != 0 {
			t.Fatalf("%s: calls = %d delays = %v, want one request and no retry", notice, srv.count(), *delays)
		}
	}
}

func TestAShortResetStillRetries(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{429, http.StatusOK}
	srv.replies = []string{`{"error":{"message":"too many requests. Resets in 30s"}}`, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`}
	client, delays := testClient(t, hts.URL, nil)
	if _, err := client.Complete(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if srv.count() != 2 || len(*delays) != 1 {
		t.Fatalf("calls = %d delays = %v, want one retry after a short reset", srv.count(), *delays)
	}
}

func TestWeeklyLimitDoesNotRetry(t *testing.T) {
	for _, stream := range []bool{false, true} {
		srv, hts := newServer(t)
		srv.statuses = []int{429}
		srv.replies = []string{`{"error":{"message":"you have reached your weekly usage limit"}}`}
		srv.headers = []http.Header{{"Retry-After": {"7200"}}}
		client, delays := testClient(t, hts.URL, nil)
		req := llm.ChatRequest{Provider: "test", Model: "m"}
		var err error
		if stream {
			_, err = client.Stream(t.Context(), req, nil)
		} else {
			_, err = client.Complete(t.Context(), req)
		}
		var failure *llm.HTTPError
		if !errors.As(err, &failure) || failure.RetryAfter != 2*time.Hour || srv.count() != 1 || len(*delays) != 0 {
			t.Fatalf("stream=%v err=%v calls=%d delays=%v", stream, err, srv.count(), *delays)
		}
	}
}
