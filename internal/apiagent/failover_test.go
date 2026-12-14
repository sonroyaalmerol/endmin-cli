package apiagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/apiagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
)

func failoverSession(t *testing.T, comp apiagent.Completer, models, fallbacks []string) (*agent.Runtime, *agent.Session, *agent.Subscription) {
	t.Helper()
	rt := newRuntime(t, apiagent.Options{Client: comp, Models: models, Default: models[0]}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	t.Cleanup(sub.Unsubscribe)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if fallbacks != nil {
		payload, err := json.Marshal(fallbacks)
		if err != nil {
			t.Fatal(err)
		}
		if err := session.SetConfig(t.Context(), "model_fallbacks", string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	return rt, session, sub
}

func TestPromptFailsOverOnClassifiedErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"rate limit", &llm.HTTPError{Status: 429}, "rate limited"},
		{"no key", fmt.Errorf("%w: openai", llm.ErrNoKey), "no API key"},
		{"auth", fmt.Errorf("%w: openai", llm.ErrAuth), "authentication failed"},
		{"provider", &llm.HTTPError{Status: 500}, "provider unavailable"},
		{"quota", &llm.HTTPError{Status: 402}, "quota exhausted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
				if n == 1 {
					return llm.ChatResponse{}, tc.err
				}
				return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
			}}
			_, session, sub := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"})
			stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
			if err != nil {
				t.Fatalf("prompt: %v", err)
			}
			if stop != acp.StopEndTurn {
				t.Fatalf("stop = %q, want end_turn", stop)
			}
			requests := comp.Requests()
			if len(requests) != 2 {
				t.Fatalf("requests = %d, want 2", len(requests))
			}
			if requests[1].Provider != "zai" || requests[1].Model != "glm-5" {
				t.Fatalf("retry provider/model = %q/%q, want zai/glm-5", requests[1].Provider, requests[1].Model)
			}
			users := 0
			for _, message := range requests[1].Messages {
				if message.Role == "user" {
					users++
				}
			}
			if users != 1 {
				t.Fatalf("retry history holds %d user messages, want 1: %+v", users, requests[1].Messages)
			}
			want := "Switched to zai/glm-5 (openai/gpt-5: " + tc.reason + ")"
			var notices []string
			var updates []acp.ConfigOptionUpdate
			for _, event := range drain(sub) {
				switch event.Type {
				case agent.EventMessageChunk:
					if chunk, ok := event.Data.(agent.TextChunk); ok {
						notices = append(notices, chunk.Content.Text)
					}
				case agent.EventSessionUpdate:
					data, ok := event.Data.(agent.SessionUpdateData)
					if !ok || data.Kind != acp.UpdateConfigOption {
						continue
					}
					var update acp.ConfigOptionUpdate
					if err := json.Unmarshal(data.Update, &update); err != nil {
						t.Fatalf("config update: %v", err)
					}
					updates = append(updates, update)
				}
			}
			if !contains(notices, want) {
				t.Fatalf("notices = %q, want %q", notices, want)
			}
			if len(updates) != 1 || len(updates[0].ConfigOptions) != 1 {
				t.Fatalf("config updates = %+v", updates)
			}
			if option := updates[0].ConfigOptions[0]; option.ID != "model" || option.CurrentValue != "zai/glm-5" {
				t.Fatalf("config option = %+v", option)
			}
			if got := session.Model(); got != "zai/glm-5" {
				t.Fatalf("session model = %q, want zai/glm-5", got)
			}
		})
	}
}

func TestPromptFailoverStopsAtExhaustion(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 429, Body: "slow down"}
	}}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5", "openai/gpt-5"})
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil {
		t.Fatal("an exhausted fallback list must fail the turn")
	}
	want := "model: all models exhausted - openai/gpt-5: rate limited; zai/glm-5: rate limited"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want it to hold %q", err.Error(), want)
	}
	if got := len(comp.Requests()); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}

func TestPromptWithoutFallbacksKeepsTheError(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
	}}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5"}, nil)
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil || !strings.Contains(err.Error(), "all models exhausted") {
		t.Fatalf("err = %v", err)
	}
	if got := len(comp.Requests()); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestPromptDoesNotFailOverWhenCancelled(t *testing.T) {
	comp := &fakeCompleter{hook: func(ctx context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, context.Canceled
	}}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock("go")}); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("prompt err = %v", err)
	}
	if got := len(comp.Requests()); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

// overflowBody is the provider wording that both failover.Classify and
// failover.IsContextOverflow treat as a context-window rejection.
const overflowBody = "maximum context length exceeded"

// rejectedBody is a request rejection that is not about the context window, so
// compaction cannot help and the model has to be benched instead.
const rejectedBody = "invalid_params"

// clippingSession mirrors failoverSession but pins a small context window so
// compaction has something to shrink. ContextWindow is not part of the shared
// helper because every other failover test relies on the default window.
func clippingSession(t *testing.T, comp apiagent.Completer, models, fallbacks []string, window int) (*agent.Runtime, *agent.Session, *agent.Subscription) {
	t.Helper()
	rt := newRuntime(t, apiagent.Options{
		Client:        comp,
		Models:        models,
		Default:       models[0],
		ContextWindow: func(string) int { return window },
	}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	t.Cleanup(sub.Unsubscribe)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if fallbacks != nil {
		payload, err := json.Marshal(fallbacks)
		if err != nil {
			t.Fatal(err)
		}
		if err := session.SetConfig(t.Context(), "model_fallbacks", string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	return rt, session, sub
}

// requestBytes is the replayable size of one request, the unit compaction
// shrinks.
func requestBytes(request llm.ChatRequest) int64 {
	var total int64
	for _, message := range request.Messages {
		total += int64(len(message.Content) + len(message.ToolCallID))
		for _, call := range message.ToolCalls {
			total += int64(len(call.Arguments))
		}
	}
	return total
}

// generation is the trailing :g<n> segment of a cache key, which is what moves
// when compaction rewrites the prompt. The provider segment changes on a model
// switch, so comparing whole keys would not isolate the generation.
func generation(cacheKey string) string {
	index := strings.LastIndex(cacheKey, ":g")
	if index < 0 {
		return ""
	}
	return cacheKey[index:]
}

func TestPromptCompactsAndRetriesTheSameModelOnContextOverflow(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: overflowBody}
		}
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	_, session, sub := clippingSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"}, 400)
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 4000))})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want a single same-model retry", len(requests))
	}
	// A context overflow is our own prompt's fault, so the retry must stay on the
	// same model instead of benching it and switching.
	if requests[1].Provider != requests[0].Provider || requests[1].Model != requests[0].Model {
		t.Fatalf("retry provider/model = %q/%q, want the same openai/gpt-5", requests[1].Provider, requests[1].Model)
	}
	if got, want := requestBytes(requests[1]), requestBytes(requests[0]); got >= want {
		t.Fatalf("retry messages are %d bytes, want fewer than the original %d", got, want)
	}
	if !strings.HasSuffix(requests[0].CacheKey, ":g0") {
		t.Fatalf("first cache key = %q, want the :g0 generation", requests[0].CacheKey)
	}
	if !strings.HasSuffix(requests[1].CacheKey, ":g1") {
		t.Fatalf("retry cache key = %q, want the compacted :g1 generation", requests[1].CacheKey)
	}
	for _, chunk := range chunkText(drain(sub), agent.EventMessageChunk) {
		if strings.Contains(chunk, "Switched to") {
			t.Fatalf("an overflow retry must not announce a model switch, got %q", chunk)
		}
	}
}

func TestPromptCompactsOnlyOncePerTurn(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= 2 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: overflowBody}
		}
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	_, session, _ := clippingSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"}, 400)
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 4000))}); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	requests := comp.Requests()
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want 3 (compact once, then fail over)", len(requests))
	}
	if requests[1].Model != requests[0].Model {
		t.Fatalf("the first retry switched model to %q, want the same model compacted", requests[1].Model)
	}
	if requests[2].Provider != "zai" || requests[2].Model != "glm-5" {
		t.Fatalf("second retry provider/model = %q/%q, want zai/glm-5", requests[2].Provider, requests[2].Model)
	}
}

func TestPromptExhaustsAfterARepeatedContextOverflow(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: overflowBody}
	}}
	_, session, _ := clippingSession(t, comp, []string{"openai/gpt-5"}, nil, 400)
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 4000))})
	if err == nil {
		t.Fatal("a repeated context overflow with no fallback must fail the turn")
	}
	// The exhausted error crosses the ACP boundary, so the slot and the attempt
	// list surface in the RPC message rather than as a *failover.ExhaustedError.
	if !strings.Contains(err.Error(), "model: all models exhausted - openai/gpt-5: request rejected") {
		t.Fatalf("err = %q, want the model slot exhausted after one compaction", err.Error())
	}
	if got := len(comp.Requests()); got != 2 {
		t.Fatalf("requests = %d, want 2 (one compacted retry, then exhaustion)", got)
	}
}

func TestPromptFailsOverWithoutCompactingOnANonOverflowRejection(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: rejectedBody}
		}
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	_, session, _ := clippingSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"}, 400)
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 4000))})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	// A rejection that is not about the context window cannot be fixed by
	// compacting, so no same-model retry happens and the generation stays put.
	if generation(requests[1].CacheKey) != generation(requests[0].CacheKey) {
		t.Fatalf("generation = %q, want it unchanged at %q", generation(requests[1].CacheKey), generation(requests[0].CacheKey))
	}
	if !strings.HasSuffix(requests[1].CacheKey, ":g0") {
		t.Fatalf("cache key = %q, want the :g0 generation", requests[1].CacheKey)
	}
	if requests[1].Provider != "zai" || requests[1].Model != "glm-5" {
		t.Fatalf("retry provider/model = %q/%q, want the zai/glm-5 fallback", requests[1].Provider, requests[1].Model)
	}
}

func TestPromptExhaustsOnANonOverflowRejectionWithoutFallbacks(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: rejectedBody}
	}}
	_, session, _ := clippingSession(t, comp, []string{"openai/gpt-5"}, nil, 400)
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil || !strings.Contains(err.Error(), "model: all models exhausted") {
		t.Fatalf("err = %v, want the model slot exhausted", err)
	}
	if got := len(comp.Requests()); got != 1 {
		t.Fatalf("requests = %d, want 1 (no same-model retry)", got)
	}
}

func TestPromptCompactsProactivelyAtTheWatermark(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
				// A prompt count past 80% of the 400-token window moves the
				// watermark even though the request itself succeeded.
				Usage: json.RawMessage(`{"prompt_tokens":1000,"completion_tokens":5}`),
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: strings.Repeat("x", 4000)}, nil
	}}
	rt := newRuntime(t, apiagent.Options{Client: comp, ContextWindow: func(string) int { return 400 }}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	if !strings.HasSuffix(requests[0].CacheKey, ":g0") {
		t.Fatalf("first cache key = %q, want the :g0 generation", requests[0].CacheKey)
	}
	if !strings.HasSuffix(requests[1].CacheKey, ":g1") {
		t.Fatalf("second cache key = %q, want the compacted :g1 generation", requests[1].CacheKey)
	}
	toolOutput := ""
	for _, message := range requests[1].Messages {
		if message.Role == "tool" {
			toolOutput = message.Content
		}
	}
	if toolOutput == "" {
		t.Fatalf("the compacted turn lost its tool result: %+v", requests[1].Messages)
	}
	// Pass 3 clips the single oversized blob, so the tool result no longer
	// replays in full.
	if len(toolOutput) >= 4000 || strings.Contains(toolOutput, strings.Repeat("x", 4000)) {
		t.Fatalf("tool output = %d bytes, want it clipped", len(toolOutput))
	}
	if !strings.HasSuffix(toolOutput, "\n[truncated]\n") {
		t.Fatalf("clipped tool output = %q, want the truncation note", toolOutput[len(toolOutput)-40:])
	}
}

func TestSetModelRejectsUnlistedModels(t *testing.T) {
	comp := &fakeCompleter{}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5"}, nil)
	err := session.SetModel(t.Context(), "nobody/model")
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("SetModel err = %v", err)
	}
	if err := session.SetModel(t.Context(), "openai/gpt-5"); err != nil {
		t.Fatalf("listed model rejected: %v", err)
	}
}

func TestSetConfigRejectsUnlistedModelsAndBadFallbacks(t *testing.T) {
	comp := &fakeCompleter{}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"})
	if err := session.SetConfig(t.Context(), "model", "nobody/model"); err == nil {
		t.Fatal("setConfig accepted an unlisted model")
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", "zai/glm-5"); err == nil {
		t.Fatal("setConfig accepted a non-array fallback list")
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", `["zai/glm-5","broken"]`); err == nil {
		t.Fatal("setConfig accepted a fallback without provider/id")
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", `["zai/glm-5"]`); err != nil {
		t.Fatalf("valid fallbacks rejected: %v", err)
	}
}

func TestConfigOptionsAdvertiseFallbacks(t *testing.T) {
	rt := newRuntime(t, apiagent.Options{Client: &fakeCompleter{}, Models: []string{"openai/gpt-5"}, Default: "openai/gpt-5"}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, option := range session.ConfigOptions() {
		if option.ID == "model_fallbacks" {
			found = true
		}
	}
	if !found {
		t.Fatalf("config options = %+v", session.ConfigOptions())
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestPromptDiscardsPartialReplyOnFailover(t *testing.T) {
	comp := &fakeStreamer{hook: func(_ context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error) {
		if req.Provider == "openai" {
			onDelta(llm.Delta{Content: "Hel"})
			return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
		}
		onDelta(llm.Delta{Content: "Hello"})
		return llm.ChatResponse{Content: "Hello", FinishReason: "stop"}, nil
	}}
	_, session, sub := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"})
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("prompt err = %v, want the 429 surfaced because text already reached the client", err)
	}
	// The partial reply is already on screen, so failover must not happen: a
	// second model would interleave a fresh answer with the visible prefix.
	if got := len(comp.Requests()); got != 1 {
		t.Fatalf("requests = %d, want 1 (no fallback after a partial reply)", got)
	}
	for _, message := range chunkText(drain(sub), agent.EventMessageChunk) {
		if strings.Contains(message, "discarded") || strings.Contains(message, "Switched to") {
			t.Fatalf("a partial reply must not emit a failover notice, got %q", message)
		}
	}
}
