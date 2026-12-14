package apiagent_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/apiagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
)

func TestPromptPullsSteeringAfterToolRound(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "finished", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools()}
	rt := newRuntime(t, apiagent.Options{Client: comp}, handler)
	var mu sync.Mutex
	var sessions []string
	rt.SetSteeringSource(func(sessionID string) []string {
		mu.Lock()
		defer mu.Unlock()
		sessions = append(sessions, sessionID)
		if len(sessions) == 1 {
			return []string{"steer A"}
		}
		return nil
	})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	second := requests[1]
	toolIndex, steerIndex := -1, -1
	for i, message := range second.Messages {
		if message.Role == "tool" {
			toolIndex = i
		}
		if message.Role == "user" && message.Content == "steer A" {
			steerIndex = i
		}
	}
	if toolIndex < 0 || steerIndex < 0 || steerIndex <= toolIndex {
		t.Fatalf("second messages = %+v", second.Messages)
	}
	mu.Lock()
	if len(sessions) != 1 || sessions[0] != session.ID() {
		t.Fatalf("steering sessions = %q, want [%s]", sessions, session.ID())
	}
	mu.Unlock()
	var chunkFound bool
	for _, event := range drain(sub) {
		if event.Type != agent.EventSessionUpdate {
			continue
		}
		data, ok := event.Data.(agent.SessionUpdateData)
		if ok && data.Kind == acp.UpdateUserMessageChunk {
			chunkFound = true
		}
	}
	if !chunkFound {
		t.Fatal("no user_message_chunk update emitted")
	}
}

type steeringNotFoundHandler struct {
	acp.ClientHandlers
	mu    sync.Mutex
	calls int
}

func (h *steeringNotFoundHandler) TakeSteering(context.Context, acp.TakeSteeringParams) (acp.TakeSteeringResult, error) {
	h.mu.Lock()
	h.calls++
	h.mu.Unlock()
	return acp.TakeSteeringResult{}, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "steering unsupported"}
}

func (h *steeringNotFoundHandler) Calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

func TestPromptStopsPullingSteeringWhenMethodNotFound(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= 2 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "read", Arguments: `{}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "finished", FinishReason: "stop"}, nil
	}}
	handler := &steeringNotFoundHandler{}
	opts := apiagent.Options{
		Client:  comp,
		Models:  []string{"openai/gpt-5"},
		Default: "openai/gpt-5",
		Dial:    pipeDial(&fakeMCP{tools: testTools()}),
	}
	proc, err := acp.Spawn(t.Context(), acp.Config{Starter: apiagent.Starter(opts), Handler: handler})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := proc.Close(ctx); err != nil {
			t.Errorf("close process: %v", err)
		}
	})
	ctx := t.Context()
	if _, err := proc.Agent.Initialize(ctx, acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	session, err := proc.Agent.NewSession(ctx, acp.NewSessionParams{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proc.Agent.Prompt(ctx, acp.PromptParams{SessionID: session.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
		t.Fatal(err)
	}
	if got := handler.Calls(); got != 1 {
		t.Fatalf("steering calls = %d, want 1", got)
	}
	if got := len(comp.Requests()); got != 3 {
		t.Fatalf("requests = %d, want 3", got)
	}
	for _, request := range comp.Requests()[1:] {
		if slices.ContainsFunc(request.Messages, func(message llm.Message) bool { return message.Role == "user" && message.Content != "go" }) {
			t.Fatalf("unexpected queued user message: %+v", request.Messages)
		}
	}
}
