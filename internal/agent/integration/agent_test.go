package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

// defaultContextWindow mirrors the package's assumed context window, which the
// usage gauge reports when a model publishes none.
const defaultContextWindow = 128_000

type fakeCompleter struct {
	mu       sync.Mutex
	requests []llm.ChatRequest
	hook     func(ctx context.Context, req llm.ChatRequest, n int) (llm.ChatResponse, error)
}

type metricEvent struct {
	scope metrics.CallScope
	kind  string
	data  any
}

type recordingMetrics struct {
	mu     sync.Mutex
	events []metricEvent
}

func (m *recordingMetrics) add(ctx context.Context, kind string, data any) {
	m.mu.Lock()
	m.events = append(m.events, metricEvent{scope: metrics.ScopeFromContext(ctx), kind: kind, data: data})
	m.mu.Unlock()
}

func (m *recordingMetrics) RecordCall(ctx context.Context, r metrics.CallRecord) {
	m.add(ctx, "call", r)
}

func (m *recordingMetrics) RecordRetry(ctx context.Context, r metrics.RetryRecord) {
	m.add(ctx, "retry", r)
}

func (m *recordingMetrics) RecordFailover(ctx context.Context, r metrics.FailoverRecord) {
	m.add(ctx, "failover", r)
}

func (m *recordingMetrics) RecordCompaction(ctx context.Context, r metrics.CompactionRecord) {
	m.add(ctx, "compaction", r)
}

func (m *recordingMetrics) RecordToolCall(ctx context.Context, r metrics.ToolRecord) {
	m.add(ctx, "tool", r)
}

func (m *recordingMetrics) RecordCacheTransition(ctx context.Context, r metrics.CacheTransition) {
	m.add(ctx, "cache", r)
}

func (m *recordingMetrics) RecordEvent(ctx context.Context, r metrics.HarnessEvent) {
	m.add(ctx, "event", r)
}

func (m *recordingMetrics) RecordRunInfo(ctx context.Context, r metrics.RunInfo) {
	m.add(ctx, "run", r)
}

func (m *recordingMetrics) Events(kind string) []metricEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []metricEvent
	for _, event := range m.events {
		if event.kind == kind {
			out = append(out, event)
		}
	}
	return out
}

func (f *fakeCompleter) Complete(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	n := len(f.requests)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, req, n)
	}
	return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
}

func (f *fakeCompleter) Requests() []llm.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llm.ChatRequest(nil), f.requests...)
}

type fakeMCP struct {
	mu    sync.Mutex
	tools []mcp.Tool
	calls []string
	hook  func(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error)
}

func (f *fakeMCP) Tools() []mcp.Tool {
	return f.tools
}

func (f *fakeMCP) Call(ctx context.Context, name string, args json.RawMessage, _ func(string)) (mcp.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, name, args)
	}
	return mcp.Result{Text: "ok"}, nil
}

func (f *fakeMCP) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func testTools() []mcp.Tool {
	return []mcp.Tool{{
		Name:        "read",
		Description: "Read a file",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
	}}
}

func pipeDial(handler mcp.Handler) func(ctx context.Context, server acp.McpServer, cwd string) (io.ReadCloser, io.WriteCloser, func() error, error) {
	return func(ctx context.Context, server acp.McpServer, _ string) (io.ReadCloser, io.WriteCloser, func() error, error) {
		name := server.Name
		if name == "" {
			name = "fake"
		}
		clientToServerR, clientToServerW := io.Pipe()
		serverToClientR, serverToClientW := io.Pipe()
		serveCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- mcp.Serve(serveCtx, clientToServerR, serverToClientW, handler, mcp.ServerInfo{Name: name, Version: "1"})
		}()
		closer := func() error {
			cancel()
			closeErr := errors.Join(clientToServerW.Close(), serverToClientW.Close())
			serveErr := <-done
			if errors.Is(serveErr, context.Canceled) {
				serveErr = nil
			}
			return errors.Join(closeErr, serveErr)
		}
		return serverToClientR, clientToServerW, closer, nil
	}
}

func apiagentNewRuntime(t *testing.T, opts agent.APIOptions, handler mcp.Handler) *agent.Runtime {
	t.Helper()
	if opts.Client == nil {
		opts.Client = &fakeCompleter{}
	}
	if len(opts.Models) == 0 {
		opts.Models = []string{"openai/gpt-5", "zai/glm-5"}
	}
	if opts.Default == "" {
		opts.Default = opts.Models[0]
	}
	if opts.Dial == nil {
		opts.Dial = pipeDial(handler)
	}
	rt, err := agent.New(t.Context(), agent.Options{
		Starter: agent.APIStarter(opts),
		Logger:  opts.Logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(ctx); err != nil {
			t.Errorf("close runtime: %v", err)
		}
	})
	return rt
}

func drain(sub *agent.Subscription) []agent.Event {
	var out []agent.Event
	for {
		select {
		case event, ok := <-sub.Events():
			if !ok {
				return out
			}
			out = append(out, event)
		default:
			return out
		}
	}
}

func assertBridgeShape(t *testing.T, call acp.ToolCallUpdate) {
	t.Helper()
	if call.Title != "mcp_workflow_read" {
		t.Fatalf("title = %q, want mcp_workflow_read", call.Title)
	}
	if call.Kind != acp.ToolKindRead {
		t.Fatalf("kind = %q, want read", call.Kind)
	}
	var input map[string]any
	if err := json.Unmarshal(call.RawInput, &input); err != nil {
		t.Fatalf("raw input: %v", err)
	}
	if input["server"] != "workflow" || input["tool"] != "read" {
		t.Fatalf("raw input = %s", call.RawInput)
	}
}

func TestPromptUsesSystemPromptToolsAndMCP(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "finished", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: "file contents"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Logger: logger}, handler)
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), SystemPrompt: prompt.Content("be brief"), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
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
	first := requests[0]
	if len(first.Messages) == 0 || first.Messages[0].Role != "system" || first.Messages[0].Content != "be brief" {
		t.Fatalf("first message = %+v", first.Messages)
	}
	if first.Provider != "openai" || first.Model != "gpt-5" {
		t.Fatalf("provider/model = %q/%q", first.Provider, first.Model)
	}
	if first.ReasoningEffort != "" {
		t.Fatalf("reasoning effort = %q, want empty", first.ReasoningEffort)
	}
	if len(first.Tools) != 1 || first.Tools[0].Name != "read" || len(first.Tools[0].Parameters) == 0 {
		t.Fatalf("tools = %+v", first.Tools)
	}
	if calls := handler.Calls(); len(calls) != 1 || calls[0] != "read" {
		t.Fatalf("mcp calls = %v", calls)
	}
	if got := session.LastAssistantText(); got != "finished" {
		t.Fatalf("assistant text = %q", got)
	}
	events := drain(sub)
	started, updated := false, false
	for _, event := range events {
		call, ok := event.Data.(acp.ToolCallUpdate)
		if !ok {
			continue
		}
		switch event.Type {
		case agent.EventToolCall:
			started = call.Status == acp.ToolStatusInProgress
			if started {
				assertBridgeShape(t, call)
			}
		case agent.EventToolCallUpdate:
			updated = call.Status == acp.ToolStatusCompleted && len(call.Content) == 1
			if updated {
				assertBridgeShape(t, call)
			}
		}
	}
	if !started || !updated {
		t.Fatalf("tool events missing: started=%v updated=%v events=%+v", started, updated, events)
	}
	if strings.Contains(logs.String(), "system prompt append is not advertised") {
		t.Fatalf("unexpected warning: %s", logs.String())
	}
	second := requests[1]
	if len(second.Messages) != 4 || second.Messages[2].Role != "assistant" || len(second.Messages[2].ToolCalls) != 1 {
		t.Fatalf("second messages = %+v", second.Messages)
	}
	// normalizeCalls mints a session-scoped id, so the answered tool message has
	// to carry the id the assistant turn asked for rather than the provider's.
	minted := second.Messages[2].ToolCalls[0].ID
	if minted == "" {
		t.Fatalf("assistant call has no id: %+v", second.Messages[2])
	}
	if second.Messages[3].Role != "tool" || second.Messages[3].Content != "file contents" || second.Messages[3].ToolCallID != minted {
		t.Fatalf("tool message = %+v, want tool_call_id %q", second.Messages[3], minted)
	}
}

func TestARunToolCallIsShownUnderTheNameOfTheToolItRuns(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: mcp.RunToolName, Arguments: `{"name":"read","arguments":{"path":"a.go"}}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "finished", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: []mcp.Tool{{Name: mcp.RunToolName, InputSchema: json.RawMessage(`{"type":"object"}`)}}, hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: "file contents"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, handler)
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")}); err != nil {
		t.Fatal(err)
	}
	var shown []acp.ToolCallUpdate
	for _, event := range drain(sub) {
		if call, ok := event.Data.(acp.ToolCallUpdate); ok && event.Type == agent.EventToolCall {
			shown = append(shown, call)
		}
	}
	if len(shown) != 1 {
		t.Fatalf("tool call events = %+v, want one", shown)
	}
	assertBridgeShape(t, shown[0])
	if calls := handler.Calls(); len(calls) != 1 || calls[0] != mcp.RunToolName {
		t.Fatalf("the server got %v, want run_tool as the model called it, for the server to check", calls)
	}
}

func TestPromptCancelDuringToolCall(t *testing.T) {
	started := make(chan struct{})
	var once sync.Once
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "recovered", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(ctx context.Context, _ string, _ json.RawMessage) (mcp.Result, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return mcp.Result{}, ctx.Err()
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, MaxTurns: 4}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		stop acp.StopReason
		err  error
	}
	results := make(chan outcome, 1)
	go func() {
		stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")})
		results <- outcome{stop: stop, err: err}
	}()
	startTimer := time.NewTimer(30 * time.Second)
	defer startTimer.Stop()
	select {
	case <-started:
	case <-startTimer.C:
		t.Fatal("the tool call never started")
	}
	if err := session.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	resultTimer := time.NewTimer(30 * time.Second)
	defer resultTimer.Stop()
	select {
	case result := <-results:
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.stop != acp.StopCancelled {
			t.Fatalf("stop = %q, want cancelled", result.stop)
		}
	case <-resultTimer.C:
		t.Fatal("the prompt did not return")
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("again")})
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
	var cancelled bool
	var pending string
	for _, message := range requests[1].Messages {
		if message.Role == "assistant" && len(message.ToolCalls) > 0 {
			pending = message.ToolCalls[len(message.ToolCalls)-1].ID
		}
		if message.Role == "tool" && pending != "" && message.ToolCallID == pending && message.Content == "cancelled" {
			cancelled = true
		}
	}
	if !cancelled {
		t.Fatalf("the cancelled tool call was left dangling: %+v", requests[1].Messages)
	}
}

func TestUnknownToolEmitsNoToolEvents(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "missing", Arguments: `{}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	for _, event := range drain(sub) {
		if event.Type == agent.EventToolCall || event.Type == agent.EventToolCallUpdate {
			t.Fatalf("unexpected tool event: %+v", event)
		}
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	second := requests[1]
	last := second.Messages[len(second.Messages)-1]
	var minted string
	for _, message := range second.Messages {
		if message.Role == "assistant" && len(message.ToolCalls) > 0 {
			minted = message.ToolCalls[0].ID
		}
	}
	if minted == "" {
		t.Fatalf("the assistant call has no id: %+v", second.Messages)
	}
	if last.Role != "tool" || last.ToolCallID != minted || last.Content != "error: unknown tool missing" {
		t.Fatalf("tool message = %+v, want tool_call_id %q", last, minted)
	}
}

func TestSetModelAndEffortReachTheRequest(t *testing.T) {
	comp := &fakeCompleter{}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	requests := comp.Requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	if requests[0].ReasoningEffort != "" {
		t.Fatalf("reasoning effort before set = %q, want empty", requests[0].ReasoningEffort)
	}
	if err := session.SetModel(t.Context(), "zai/glm-5"); err != nil {
		t.Fatal(err)
	}
	if err := session.SetEffort(t.Context(), "high"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("again")}); err != nil {
		t.Fatal(err)
	}
	requests = comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	second := requests[1]
	if second.Provider != "zai" || second.Model != "glm-5" {
		t.Fatalf("provider/model = %q/%q", second.Provider, second.Model)
	}
	if second.ReasoningEffort != "high" {
		t.Fatalf("reasoning effort = %q", second.ReasoningEffort)
	}
}

func TestPromptSkipsUsageUpdateWhenEmpty(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	for _, event := range drain(sub) {
		if event.Type == agent.EventUsage {
			t.Fatalf("unexpected usage event: %+v", event.Data)
		}
	}
}

func TestPromptStopsAtMaxTurns(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		return llm.ChatResponse{
			ToolCalls:    []llm.ToolCall{{ID: "call-" + string(rune('0'+n)), Name: "read", Arguments: `{}`}},
			FinishReason: "tool_calls",
		}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, MaxTurns: 2}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopMaxTurnRequests {
		t.Fatalf("stop = %q, want max_turn_requests", stop)
	}
	if requests := comp.Requests(); len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
}

func TestPromptStopsWhenOneCallRepeats(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		return llm.ChatResponse{
			ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "read", Arguments: `{}`}},
			FinishReason: "tool_calls",
		}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopMaxTurnRequests {
		t.Fatalf("stop = %q, want max_turn_requests", stop)
	}
	requests := comp.Requests()
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want 3: a fresh call, one notice and a stop on the repeat", len(requests))
	}
	hasNotice := func(index int) bool {
		body, _ := json.Marshal(requests[index].Messages)
		return strings.Contains(string(body), toolloop.StallNotice)
	}
	if hasNotice(1) || !hasNotice(2) {
		t.Fatalf("stall notice on request 1 = %v and 2 = %v; want it sent once after the first stale turn", hasNotice(1), hasNotice(2))
	}
}

func TestPromptIgnoresRepeatedWaitOnlyTurns(t *testing.T) {
	for _, name := range []string{toolloop.WaitUntilToolName, "ops_wait", "worker_wait"} {
		t.Run(name, func(t *testing.T) {
			tools := append(testTools(), mcp.Tool{Name: name, Description: "Wait", InputSchema: json.RawMessage(`{"type":"object"}`)})
			comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
				if n <= 3 {
					return llm.ChatResponse{
						ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: name, Arguments: `{"seconds":1}`}},
						FinishReason: "tool_calls",
					}, nil
				}
				return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
			}}
			handler := &fakeMCP{tools: tools, hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
				return mcp.Result{Text: "timed out"}, nil
			}}
			rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, handler)
			session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
			if err != nil {
				t.Fatal(err)
			}
			stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
			if err != nil {
				t.Fatal(err)
			}
			if stop != acp.StopEndTurn {
				t.Fatalf("stop = %q, want end_turn after repeated wait-only turns", stop)
			}
			requests := comp.Requests()
			if len(requests) != 4 {
				t.Fatalf("requests = %d, want 4: three waits and a final answer", len(requests))
			}
			for i, request := range requests {
				body, _ := json.Marshal(request.Messages)
				if strings.Contains(string(body), toolloop.StallNotice) {
					t.Fatalf("request %d holds a stall notice; a wait-only turn must not count as a stall", i)
				}
			}
		})
	}
}

func TestPromptCompactionClearsTheStallTrail(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		switch n {
		case 1:
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
				Usage:        json.RawMessage(`{"prompt_tokens":1000,"completion_tokens":5}`),
			}, nil
		case 2:
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-2", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: strings.Repeat("x", 4000)}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, ContextWindow: func(string) int { return 400 }}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	if got := session.CompactionGen(); got == 0 {
		t.Fatal("precondition failed: no compaction happened, so the test cannot tell whether a repeat survived it")
	}
	requests := comp.Requests()
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(requests))
	}
	body, _ := json.Marshal(requests[2].Messages)
	if strings.Contains(string(body), toolloop.StallNotice) {
		t.Fatal("the repeat after compaction sent a stall notice; the cleared trail must treat the call as fresh")
	}
}

func TestPromptFreshCallResetsStaleTurns(t *testing.T) {
	calls := []llm.ToolCall{
		{ID: "1", Name: "read", Arguments: `{"path":"a.go"}`},
		{ID: "2", Name: "read", Arguments: `{"path":"a.go"}`},
		{ID: "3", Name: "read", Arguments: `{"path":"b.go"}`},
		{ID: "4", Name: "read", Arguments: `{"path":"a.go"}`},
	}
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= len(calls) {
			return llm.ChatResponse{ToolCalls: []llm.ToolCall{calls[n-1]}, FinishReason: "tool_calls"}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn after a fresh call reset the stale count", stop)
	}
	requests := comp.Requests()
	if len(requests) != len(calls)+1 {
		t.Fatalf("requests = %d, want %d", len(requests), len(calls)+1)
	}
	body, _ := json.Marshal(requests[len(calls)].Messages)
	if got := strings.Count(string(body), toolloop.StallNotice); got != 2 {
		t.Fatalf("stall notices = %d, want 2: one per stale turn around the fresh call", got)
	}
}

func TestPromptCutCallsCountTowardsAStall(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= 10 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "length",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopMaxTurnRequests {
		t.Fatalf("stop = %q, want max_turn_requests when a cut call repeats", stop)
	}
	if got := len(comp.Requests()); got != 3 {
		t.Fatalf("requests = %d, want 3: a fresh cut call, one notice and a stop on the repeat", got)
	}
}

func TestPromptCutWaitCallsCountTowardsAStall(t *testing.T) {
	tools := append(testTools(), mcp.Tool{Name: "worker_wait", Description: "Wait", InputSchema: json.RawMessage(`{"type":"object"}`)})
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= 10 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "worker_wait", Arguments: `{"seconds":1}`}},
				FinishReason: "length",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: tools})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopMaxTurnRequests {
		t.Fatalf("stop = %q, want max_turn_requests when a cut wait call repeats", stop)
	}
	if got := len(comp.Requests()); got != 3 {
		t.Fatalf("requests = %d, want 3: a fresh cut wait, one notice and a stop on the repeat", got)
	}
}

func TestPromptSteeringResetsTheStallTrail(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= 4 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	var mu sync.Mutex
	pulls := 0
	rt.SetSteeringSource(func(string) []string {
		mu.Lock()
		defer mu.Unlock()
		pulls++
		if pulls == 3 {
			return []string{"steer now"}
		}
		return nil
	})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn after steering reset the stall trail", stop)
	}
	requests := comp.Requests()
	if len(requests) != 5 {
		t.Fatalf("requests = %d, want 5", len(requests))
	}
	body, _ := json.Marshal(requests[3].Messages)
	if !strings.Contains(string(body), "steer now") {
		t.Fatal("the steering message is missing from the request after it arrived")
	}
}

func TestPromptAllowsTwoHundredDistinctCalls(t *testing.T) {
	const calls = 200
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= calls {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "read", Arguments: fmt.Sprintf(`{"path":"p%d"}`, n)}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn after %d distinct calls", stop, calls)
	}
	if requests := comp.Requests(); len(requests) != calls+1 {
		t.Fatalf("requests = %d, want %d distinct calls and a final answer", len(requests), calls)
	}
}

func TestNewSessionFailsWhenMCPDialFails(t *testing.T) {
	opts := agent.APIOptions{
		Client: &fakeCompleter{},
		Dial: func(context.Context, acp.McpServer, string) (io.ReadCloser, io.WriteCloser, func() error, error) {
			return nil, nil, nil, errors.New("no server")
		},
	}
	rt := apiagentNewRuntime(t, opts, nil)
	_, err := rt.NewSession(t.Context(), agent.SessionOptions{
		Cwd:        t.TempDir(),
		McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}},
	})
	if err == nil || !strings.Contains(err.Error(), "no server") {
		t.Fatalf("err = %v", err)
	}
}

func TestPromptUsageUpdateCarriesContextWindow(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{
			Content:      "ok",
			FinishReason: "stop",
			Usage:        json.RawMessage(`{"prompt_tokens":11,"completion_tokens":5,"total_tokens":16}`),
		}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{
		Client: comp,
		ContextWindow: func(model string) int {
			if model == "openai/gpt-5" {
				return 200000
			}
			return 0
		},
	}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	sizes := func() []int64 {
		t.Helper()
		var out []int64
		for _, event := range drain(sub) {
			if event.Type != agent.EventUsage {
				continue
			}
			usage, ok := event.Data.(acp.UsageUpdate)
			if !ok {
				t.Fatalf("usage event data = %T", event.Data)
			}
			out = append(out, usage.Size)
		}
		return out
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	if got := sizes(); !slices.Equal(got, []int64{200000}) {
		t.Fatalf("usage sizes = %v, want the configured context window", got)
	}
	if err := session.SetModel(t.Context(), "zai/glm-5"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("again")}); err != nil {
		t.Fatal(err)
	}
	// An unknown window falls back to the assumed default so the gauge and the
	// compaction watermark still work.
	if got := sizes(); !slices.Equal(got, []int64{defaultContextWindow}) {
		t.Fatalf("usage sizes for an unknown window = %v, want %d", got, defaultContextWindow)
	}
}

func toolResults(request llm.ChatRequest) []string {
	var out []string
	for _, message := range request.Messages {
		if message.Role == "tool" {
			out = append(out, message.Content)
		}
	}
	return out
}

// TestReadsOfOneTurnOverlap has every read wait for the other, and cancels
// nothing: the results still come back in the order of the calls.
func TestReadsOfOneTurnOverlap(t *testing.T) {
	calls := []llm.ToolCall{{ID: "1", Name: "read", Arguments: `{"path":"a"}`}, {ID: "2", Name: "read", Arguments: `{"path":"b"}`}}
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{ToolCalls: calls, FinishReason: "tool_calls"}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	met := make(chan struct{})
	handler := &readers{fakeMCP{tools: testTools(), hook: func(ctx context.Context, _ string, args json.RawMessage) (mcp.Result, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		select {
		case met <- struct{}{}:
		case <-met:
		case <-ctx.Done():
			return mcp.Result{}, errors.New("the reads did not overlap")
		}
		return mcp.Result{Text: string(args)}, nil
	}}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("read both")}); err != nil {
		t.Fatal(err)
	}
	if got := toolResults(comp.Requests()[1]); !slices.Equal(got, []string{`{"path":"a"}`, `{"path":"b"}`}) {
		t.Fatalf("results = %q", got)
	}
}

type readers struct{ fakeMCP }

func (*readers) Parallel(string) bool { return true }

func TestCancelKeepsTheReadThatFinished(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{ToolCalls: []llm.ToolCall{{ID: "1", Name: "read", Arguments: `{"path":"fast"}`}, {ID: "2", Name: "read", Arguments: `{"path":"slow"}`}}, FinishReason: "tool_calls"}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &readers{fakeMCP{tools: testTools(), hook: func(ctx context.Context, _ string, args json.RawMessage) (mcp.Result, error) {
		if strings.Contains(string(args), "fast") {
			return mcp.Result{Text: "fast result"}, nil
		}
		<-ctx.Done()
		return mcp.Result{}, ctx.Err()
	}}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, handler)
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	var watching sync.WaitGroup
	watching.Go(func() {
		for event := range sub.Events() {
			if call, ok := event.Data.(acp.ToolCallUpdate); ok && call.Status == acp.ToolStatusCompleted {
				if err := session.Cancel(t.Context()); err != nil {
					t.Error(err)
				}
				return
			}
		}
	})
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("read both")})
	if err != nil || stop != acp.StopCancelled {
		t.Fatalf("stop = %q, %v", stop, err)
	}
	watching.Wait()
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go on")}); err != nil {
		t.Fatal(err)
	}
	if got := toolResults(comp.Requests()[1]); !slices.Equal(got, []string{"fast result", "cancelled"}) {
		t.Fatalf("results = %q", got)
	}
}

func TestPromptRecordsToolCallWithScope(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: "file contents"}, nil
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Metrics: rec, RunID: "run-1"}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	tools := rec.Events("tool")
	if len(tools) != 1 {
		t.Fatalf("tool records = %d, want 1", len(tools))
	}
	record, ok := tools[0].data.(metrics.ToolRecord)
	if !ok || record.Name != "read" || record.Status != "ok" || record.ResultBytes != int64(len("file contents")) {
		t.Fatalf("tool record = %+v, want read ok with %d result bytes", tools[0].data, len("file contents"))
	}
	if tools[0].scope.RunID != "run-1" || tools[0].scope.SessionID != session.ID() {
		t.Fatalf("scope = %+v, want run-1 and session %s", tools[0].scope, session.ID())
	}
}

func TestPromptRecordsToolCallError(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{}, errors.New("boom")
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Metrics: rec, RunID: "run-1"}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	tools := rec.Events("tool")
	if len(tools) != 1 {
		t.Fatalf("tool records = %d, want 1", len(tools))
	}
	record, ok := tools[0].data.(metrics.ToolRecord)
	if !ok || record.Name != "read" || record.Status != "error" {
		t.Fatalf("tool record = %+v, want read error", tools[0].data)
	}
}

func TestPromptScopesTheCompleterContext(t *testing.T) {
	var got metrics.CallScope
	comp := &fakeCompleter{hook: func(ctx context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		got = metrics.ScopeFromContext(ctx)
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, RunID: "run-1"}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	if got.RunID != "run-1" || got.SessionID != session.ID() || got.Operation != "chat" {
		t.Fatalf("completer scope = %+v, want run-1, session %s and operation chat", got, session.ID())
	}
}

func TestPromptDoesNotRecordCallMetrics(t *testing.T) {
	comp := &fakeCompleter{hook: func(context.Context, llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{
			Content:      "ok",
			FinishReason: "stop",
			Usage:        json.RawMessage(`{"prompt_tokens":10,"completion_tokens":5}`),
		}, nil
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Metrics: rec, RunID: "run-1"}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	if got := len(rec.Events("call")); got != 0 {
		t.Fatalf("call records = %d, want 0 because llm.Client is the sole API call recorder", got)
	}
}

func TestPromptRecordsWatermarkCompaction(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
				Usage:        json.RawMessage(`{"prompt_tokens":1000,"completion_tokens":5}`),
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: strings.Repeat("x", 4000)}, nil
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, ContextWindow: func(string) int { return 400 }, Metrics: rec, RunID: "run-1"}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	compactions := rec.Events("compaction")
	if len(compactions) != 1 {
		t.Fatalf("compaction records = %d, want 1 at the watermark", len(compactions))
	}
	record, ok := compactions[0].data.(metrics.CompactionRecord)
	if !ok || record.Trigger != "watermark" || record.TokensSaved <= 0 || record.TokensSaved != record.TokensBefore-record.TokensAfter {
		t.Fatalf("compaction record = %+v, want a watermark compaction that saved tokens", compactions[0].data)
	}
	if compactions[0].scope.RunID != "run-1" || compactions[0].scope.SessionID != session.ID() {
		t.Fatalf("scope = %+v, want run-1 and session %s", compactions[0].scope, session.ID())
	}
}

const reportedUsage = `{"prompt_tokens":5000,"completion_tokens":5}`

func growthSession(t *testing.T, resultBytes int, usage json.RawMessage) *recordingMetrics {
	t.Helper()
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
				Usage:        usage,
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: strings.Repeat("x", resultBytes)}, nil
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, ContextWindow: func(string) int { return 10_000 }, Metrics: rec}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestPromptCompactsWhenNewResultsCrossTheWatermark(t *testing.T) {
	if got := len(growthSession(t, 16_000, json.RawMessage(reportedUsage)).Events("compaction")); got != 1 {
		t.Fatalf("compactions = %d, want 1 because the result adds 4000 tokens to the reported 5000", got)
	}
}

func TestPromptKeepsTheHistoryWhenNewResultsStayBelowTheWatermark(t *testing.T) {
	if got := len(growthSession(t, 4_000, json.RawMessage(reportedUsage)).Events("compaction")); got != 0 {
		t.Fatalf("compactions = %d, want none because the result adds only 1000 tokens to the reported 5000", got)
	}
}

func TestPromptCompactsWhenTheProviderReportsNoUsage(t *testing.T) {
	if got := len(growthSession(t, 32_000, nil).Events("compaction")); got != 1 {
		t.Fatalf("compactions = %d, want 1 because the estimate alone crosses the watermark", got)
	}
}

func TestPromptMasksRoutineOutputBeforeAFailedProgram(t *testing.T) {
	const turns, window = 12, 30_000
	failure := "TestDiscountBoundary failed\n" + strings.Repeat("f", 8<<10) + "\nexit code: 1"
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n > turns {
			return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
		}
		name := "read"
		if n == 1 {
			name = toolloop.RunProgramToolName
		}
		return llm.ChatResponse{ToolCalls: []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: name, Arguments: fmt.Sprintf(`{"path":"%d.go"}`, n)}}, FinishReason: "tool_calls"}, nil
	}}
	tools := testTools()
	program := tools[0]
	program.Name = toolloop.RunProgramToolName
	handler := &fakeMCP{tools: append(tools, program), hook: func(_ context.Context, name string, _ json.RawMessage) (mcp.Result, error) {
		if name == toolloop.RunProgramToolName {
			return mcp.Result{Text: failure}, nil
		}
		return mcp.Result{Text: strings.Repeat("x", 8<<10)}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, ContextWindow: func(string) int { return window }}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	requests := comp.Requests()
	var results []string
	for _, message := range requests[len(requests)-1].Messages {
		if message.Role == "tool" {
			results = append(results, message.Content)
		}
	}
	if !strings.HasPrefix(results[1], contextbudget.CompactedOutput) {
		t.Fatalf("precondition: routine output starts %q, want it masked", results[1][:40])
	}
	if results[0] != failure {
		t.Fatalf("failed program output starts %q, want it whole while routine output can give way", results[0][:40])
	}
}

func TestPromptRecordsOverflowCompaction(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: overflowBody}
		}
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{
		Client:        comp,
		ContextWindow: func(string) int { return overflowWindow },
		Metrics:       rec,
		RunID:         "run-1",
	}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 4000))}); err != nil {
		t.Fatal(err)
	}
	compactions := rec.Events("compaction")
	if len(compactions) != 1 {
		t.Fatalf("compaction records = %d, want 1 on a context overflow", len(compactions))
	}
	record, ok := compactions[0].data.(metrics.CompactionRecord)
	if !ok || record.Trigger != "overflow" || record.TokensSaved <= 0 {
		t.Fatalf("compaction record = %+v, want an overflow compaction that saved tokens", compactions[0].data)
	}
}

func TestPromptRecordsFailover(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
		}
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{
		Client:  comp,
		Models:  []string{"openai/gpt-5", "zai/glm-5"},
		Default: "openai/gpt-5",
		Metrics: rec,
		RunID:   "run-1",
	}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal([]string{"zai/glm-5"})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", string(payload)); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	failovers := rec.Events("failover")
	if len(failovers) != 1 {
		t.Fatalf("failover records = %d, want 1", len(failovers))
	}
	record, ok := failovers[0].data.(metrics.FailoverRecord)
	if !ok || record.FromProvider != "openai" || record.FromModel != "gpt-5" || record.ToProvider != "zai" || record.ToModel != "glm-5" || record.Reason != "rate limited" {
		t.Fatalf("failover record = %+v, want openai/gpt-5 to zai/glm-5 rate limited", failovers[0].data)
	}
	if failovers[0].scope.RunID != "run-1" || failovers[0].scope.SessionID != session.ID() {
		t.Fatalf("scope = %+v, want run-1 and session %s", failovers[0].scope, session.ID())
	}
}

func TestAccountFailoverKeepsTheModelAndReportsTheSwitch(t *testing.T) {
	source := &accountSecretSource{
		accounts: map[string][]string{"openai": {"default", "work"}},
		keys: map[string]string{
			"openai/default": "key-default",
			"openai/work":    "key-work",
		},
	}
	comp := &fakeCompleter{hook: func(ctx context.Context, req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		if llm.AccountFor(ctx, req.Provider) == "work" {
			return llm.ChatResponse{Content: "from work", FinishReason: "stop"}, nil
		}
		return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{
		Client:   comp,
		Accounts: source,
		Models:   []string{"openai/gpt-5", "zai/glm-5"},
		Default:  "openai/gpt-5",
		Metrics:  rec,
		RunID:    "run-1",
	}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal([]string{"zai/glm-5"})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", string(payload)); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2 on the same model across two accounts", len(requests))
	}
	for i, req := range requests {
		if req.Provider != "openai" || req.Model != "gpt-5" {
			t.Fatalf("request %d = %s/%s, want openai/gpt-5 without switching models", i+1, req.Provider, req.Model)
		}
	}
	if failovers := rec.Events("failover"); len(failovers) != 0 {
		t.Fatalf("failover records = %d, want none while another account succeeds", len(failovers))
	}
	retries := rec.Events("retry")
	if len(retries) != 1 {
		t.Fatalf("retry records = %d, want 1 for the account switch", len(retries))
	}
	if record, ok := retries[0].data.(metrics.RetryRecord); !ok || record.Reason != "account" || record.Attempt != 1 || record.Provider != "openai" {
		t.Fatalf("retry record = %+v, want an account retry for openai", retries[0].data)
	}
	var accounts []acp.AccountUpdate
	for _, event := range drain(sub) {
		if event.Type != agent.EventSessionUpdate {
			continue
		}
		data, ok := event.Data.(agent.SessionUpdateData)
		if !ok || data.Kind != acp.UpdateAccount {
			continue
		}
		var update acp.AccountUpdate
		if err := json.Unmarshal(data.Update, &update); err != nil {
			t.Fatal(err)
		}
		accounts = append(accounts, update)
	}
	if len(accounts) != 1 {
		t.Fatalf("account updates = %d, want 1", len(accounts))
	}
	want := acp.AccountUpdate{SessionUpdate: acp.UpdateAccount, Provider: "openai", Account: "work", From: "default", Reason: "rate limited"}
	if accounts[0] != want {
		t.Fatalf("account update = %+v, want %+v", accounts[0], want)
	}
}

func TestAccountFailoverMarksTheModelAfterEveryAccountFails(t *testing.T) {
	source := &accountSecretSource{
		accounts: map[string][]string{"openai": {"default", "work"}},
		keys: map[string]string{
			"openai/default": "key-default",
			"openai/work":    "key-work",
		},
	}
	var calls []string
	comp := &fakeCompleter{hook: func(ctx context.Context, req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		calls = append(calls, req.Provider+"/"+req.Model+"@"+llm.AccountFor(ctx, req.Provider))
		if req.Provider == "openai" {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
		}
		return llm.ChatResponse{Content: "from fallback", FinishReason: "stop"}, nil
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{
		Client:   comp,
		Accounts: source,
		Models:   []string{"openai/gpt-5", "zai/glm-5"},
		Default:  "openai/gpt-5",
		Metrics:  rec,
		RunID:    "run-1",
	}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal([]string{"zai/glm-5"})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", string(payload)); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	wantCalls := []string{"openai/gpt-5@default", "openai/gpt-5@work", "zai/glm-5@"}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", calls, wantCalls)
	}
	failovers := rec.Events("failover")
	if len(failovers) != 1 {
		t.Fatalf("failover records = %d, want 1 after both accounts failed", len(failovers))
	}
	if record, ok := failovers[0].data.(metrics.FailoverRecord); !ok || record.FromProvider != "openai" || record.FromModel != "gpt-5" || record.ToProvider != "zai" || record.ToModel != "glm-5" || record.Reason != "rate limited" {
		t.Fatalf("failover record = %+v, want openai/gpt-5 to zai/glm-5 rate limited", failovers[0].data)
	}
}

func TestAccountFailoverNamesEveryFailedAccountWhenNoFallbackWorks(t *testing.T) {
	source := &accountSecretSource{
		accounts: map[string][]string{"openai": {"default", "work"}},
		keys: map[string]string{
			"openai/default": "key-default",
			"openai/work":    "key-work",
		},
	}
	comp := &fakeCompleter{hook: func(context.Context, llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{
		Client:   comp,
		Accounts: source,
		Models:   []string{"openai/gpt-5"},
		Default:  "openai/gpt-5",
	}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil {
		t.Fatal("Prompt succeeded, want every account to fail")
	}
	var rpcErr *acp.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("err = %v, want *acp.RPCError", err)
	}
	if rpcErr.Code != acp.CodeInternalError {
		t.Fatalf("rpc code = %d, want %d", rpcErr.Code, acp.CodeInternalError)
	}
	for _, want := range []string{"default rate limited", "work rate limited"} {
		if !strings.Contains(rpcErr.Message, want) {
			t.Fatalf("rpc message = %q, want it to carry %q", rpcErr.Message, want)
		}
	}
}

func TestPromptRecordsCacheTransitions(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	usages := []string{cachedUsage, cachedUsage, uncachedUsage}
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Content: "ok", FinishReason: "stop", Usage: json.RawMessage(usages[n-1])}, nil
	}}
	rec := &recordingMetrics{}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Now: clock.Now, Metrics: rec, RunID: "run-1"}, &fakeMCP{tools: testTools()})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	promptNext(t, session)
	promptNext(t, session)
	clock.advance(6 * time.Minute)
	promptNext(t, session)
	transitions := rec.Events("cache")
	if len(transitions) != 3 {
		t.Fatalf("cache transition records = %d, want 3", len(transitions))
	}
	for i, want := range []string{"cold_to_warm", "warm_hit", "warm_to_cold"} {
		record, ok := transitions[i].data.(metrics.CacheTransition)
		if !ok || record.Kind != want {
			t.Fatalf("transition %d = %+v, want %s", i, transitions[i].data, want)
		}
		if record.Provider != "openai" || record.RequestModel != "gpt-5" {
			t.Fatalf("transition %d model = %q/%q, want openai/gpt-5", i, record.Provider, record.RequestModel)
		}
		if transitions[i].scope.RunID != "run-1" || transitions[i].scope.SessionID != session.ID() {
			t.Fatalf("transition %d scope = %+v, want run-1 and session %s", i, transitions[i].scope, session.ID())
		}
	}
}

func TestColdPromptCacheRecordsColdCompaction(t *testing.T) {
	rec := &recordingMetrics{}
	_, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, metrics: rec, runID: "run-1"})
	clock.advance(6 * time.Minute)
	promptNext(t, session)
	compactions := rec.Events("compaction")
	if len(compactions) != 1 {
		t.Fatalf("compaction records = %d, want 1 on a cold prompt cache", len(compactions))
	}
	record, ok := compactions[0].data.(metrics.CompactionRecord)
	if !ok || record.Trigger != "cold_cache" || record.TokensSaved <= 0 || record.TokensSaved != record.TokensBefore-record.TokensAfter {
		t.Fatalf("compaction record = %+v, want a cold_cache compaction that saved tokens", compactions[0].data)
	}
	if compactions[0].scope.RunID != "run-1" || compactions[0].scope.SessionID != session.ID() {
		t.Fatalf("scope = %+v, want run-1 and session %s", compactions[0].scope, session.ID())
	}
}

func TestOnlySessionsWithoutAPromptAreReportedUnused(t *testing.T) {
	var unused []string
	rt, err := agent.New(t.Context(), agent.Options{
		Starter: agent.APIStarter(agent.APIOptions{Client: &fakeCompleter{}, Models: []string{"openai/gpt-5"}, Default: "openai/gpt-5"}),
		Unused:  func(ids []string) { unused = ids },
	})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for range 2 {
		session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) == 0 {
			if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("hello")}); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, session.ID())
	}
	if err := rt.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(unused, ids[1:]) {
		t.Fatalf("unused = %v, want %v", unused, ids[1:])
	}
}

func TestCallCutOffByTheOutputLimitIsNotRun(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls: []llm.ToolCall{
					{ID: "a", Name: "read", Arguments: `{"path":"a.go"}`},
					{ID: "b", Name: "read", Arguments: `{}`},
				},
				FinishReason: "length",
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: "file contents"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")}); err != nil {
		t.Fatal(err)
	}
	if calls := handler.Calls(); len(calls) != 1 {
		t.Fatalf("mcp calls = %v, want only the complete call run", calls)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	msgs := requests[1].Messages
	last := msgs[len(msgs)-1]
	if last.Role != "tool" || !strings.Contains(last.Content, "output limit") || last.ToolCallID != msgs[len(msgs)-3].ToolCalls[1].ID {
		t.Fatalf("cut call answer = %+v", last)
	}
}
