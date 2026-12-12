package apiagent_test

import (
	"context"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/apiagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
)

type fakeStreamer struct {
	mu       sync.Mutex
	requests []llm.ChatRequest
	hook     func(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error)
}

func (f *fakeStreamer) Complete(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	return llm.ChatResponse{Content: "non-stream", FinishReason: "stop"}, nil
}

func (f *fakeStreamer) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, req, onDelta)
	}
	return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
}

func (f *fakeStreamer) Requests() []llm.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llm.ChatRequest(nil), f.requests...)
}

func chunkText(events []agent.Event, eventType agent.EventType) []string {
	var out []string
	for _, event := range events {
		if event.Type != eventType {
			continue
		}
		chunk, ok := event.Data.(agent.TextChunk)
		if !ok {
			continue
		}
		out = append(out, chunk.Content.Text)
	}
	return out
}

func TestPromptStreamsReasoningAndContent(t *testing.T) {
	comp := &fakeStreamer{hook: func(_ context.Context, _ llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error) {
		onDelta(llm.Delta{Reasoning: "weigh "})
		onDelta(llm.Delta{Reasoning: "options"})
		onDelta(llm.Delta{Content: "final "})
		onDelta(llm.Delta{Content: "answer"})
		return llm.ChatResponse{Content: "final answer", Reasoning: "weigh options", FinishReason: "stop"}, nil
	}}
	rt := newRuntime(t, apiagent.Options{Client: comp}, &fakeMCP{tools: testTools()})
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
	events := drain(sub)
	thoughts := chunkText(events, agent.EventThoughtChunk)
	messages := chunkText(events, agent.EventMessageChunk)
	if len(thoughts) != 2 || thoughts[0] != "weigh " || thoughts[1] != "options" {
		t.Fatalf("thoughts = %q", thoughts)
	}
	if len(messages) != 2 || messages[0] != "final " || messages[1] != "answer" {
		t.Fatalf("messages = %q", messages)
	}
	firstMessage, firstThought := -1, -1
	for i, event := range events {
		switch event.Type {
		case agent.EventThoughtChunk:
			if firstThought < 0 {
				firstThought = i
			}
		case agent.EventMessageChunk:
			if firstMessage < 0 {
				firstMessage = i
			}
		}
	}
	if firstThought < 0 || firstMessage < 0 || firstThought > firstMessage {
		t.Fatalf("thought/message order = %d/%d in %v", firstThought, firstMessage, events)
	}
	if got := session.LastAssistantText(); got != "final answer" {
		t.Fatalf("assistant text = %q, want the streamed text once", got)
	}
	requests := comp.Requests()
	if len(requests) != 1 || requests[0].Model != "gpt-5" || requests[0].Provider != "openai" {
		t.Fatalf("requests = %+v", requests)
	}
}

func TestPromptEmitsReasoningFromAPlainCompleter(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Content: "answer", Reasoning: "why", FinishReason: "stop"}, nil
	}}
	rt := newRuntime(t, apiagent.Options{Client: comp}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")}); err != nil {
		t.Fatal(err)
	}
	events := drain(sub)
	thoughts := chunkText(events, agent.EventThoughtChunk)
	messages := chunkText(events, agent.EventMessageChunk)
	if len(thoughts) != 1 || thoughts[0] != "why" {
		t.Fatalf("thoughts = %q", thoughts)
	}
	if len(messages) != 1 || messages[0] != "answer" {
		t.Fatalf("messages = %q", messages)
	}
	if got := session.LastAssistantText(); got != "answer" {
		t.Fatalf("assistant text = %q", got)
	}
}

func TestPromptStreamsEachTurn(t *testing.T) {
	comp := &fakeStreamer{}
	comp.hook = func(_ context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error) {
		if len(req.Messages) == 1 {
			onDelta(llm.Delta{Content: "let me look"})
			return llm.ChatResponse{
				Content:      "let me look",
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		onDelta(llm.Delta{Content: "done"})
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}
	rt := newRuntime(t, apiagent.Options{Client: comp}, &fakeMCP{tools: testTools()})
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
	events := drain(sub)
	if messages := chunkText(events, agent.EventMessageChunk); len(messages) != 2 || messages[0] != "let me look" || messages[1] != "done" {
		t.Fatalf("messages = %q", messages)
	}
	if requests := comp.Requests(); len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
}
