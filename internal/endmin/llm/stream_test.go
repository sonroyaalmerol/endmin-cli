package llm_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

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
	client := compatClient(hts.URL, modelconfig.ProviderOpenAI, &modelconfig.ProviderCompat{
		SupportsUsageInStreaming: boolPtr(false),
	})
	if _, err := client.Stream(t.Context(), llm.ChatRequest{Provider: modelconfig.ProviderOpenAI, Model: "gpt-5"}, nil); err != nil {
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
		modelconfig.ProviderOpenAI,
		modelconfig.ProviderOpenRouter,
		modelconfig.ProviderDeepSeek,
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
		Providers: map[string]modelconfig.Provider{"test": {BaseURL: "https://example.test/v1"}},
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
