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
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	messages := chunkText(drain(sub), agent.EventMessageChunk)
	if len(messages) != 3 {
		t.Fatalf("messages = %q", messages)
	}
	if messages[0] != "Hel" || messages[2] != "Hello" {
		t.Fatalf("messages = %q", messages)
	}
	notice := messages[1]
	want := "partial reply from openai/gpt-5 discarded (rate limited); retrying with zai/glm-5"
	if !strings.Contains(notice, want) {
		t.Fatalf("notice = %q, want it to hold %q", notice, want)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	for _, message := range requests[1].Messages {
		if message.Role == "assistant" {
			t.Fatalf("retry history holds a partial assistant message: %+v", requests[1].Messages)
		}
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("again")}); err != nil {
		t.Fatalf("second prompt: %v", err)
	}
	history := comp.Requests()[2].Messages
	assistants := 0
	for _, message := range history {
		if message.Role != "assistant" {
			continue
		}
		assistants++
		if message.Content != "Hello" {
			t.Fatalf("assistant history = %q, want Hello", message.Content)
		}
	}
	if assistants != 1 {
		t.Fatalf("assistant messages = %d, want 1: %+v", assistants, history)
	}
}
