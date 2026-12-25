package integration_test

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

// killableDial serves handler like pipeDial and can kill the server it
// started last, as pkill does to a bridge process.
type killableDial struct {
	handler mcp.Handler
	mu      sync.Mutex
	dials   int
	kill    func() error
}

func (k *killableDial) dial(ctx context.Context, server acp.McpServer, cwd string) (io.ReadCloser, io.WriteCloser, func() error, error) {
	r, w, closer, err := pipeDial(k.handler)(ctx, server, cwd)
	if err != nil {
		return nil, nil, nil, err
	}
	var once sync.Once
	var closeErr error
	closeOnce := func() error {
		once.Do(func() { closeErr = closer() })
		return closeErr
	}
	k.mu.Lock()
	k.dials++
	k.kill = closeOnce
	k.mu.Unlock()
	return r, w, closeOnce, nil
}

func (k *killableDial) killServer() {
	k.mu.Lock()
	kill := k.kill
	k.mu.Unlock()
	if err := kill(); err != nil {
		panic(err)
	}
}

func (k *killableDial) Dials() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.dials
}

func TestToolServerKilledBetweenCallsIsStartedAgain(t *testing.T) {
	handler := &fakeMCP{tools: testTools()}
	dial := &killableDial{handler: handler}
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		switch n {
		case 1, 2:
			if n == 2 {
				dial.killServer()
			}
			return llm.ChatResponse{ToolCalls: []llm.ToolCall{{ID: string(rune('0' + n)), Name: "read", Arguments: `{"path":"a"}`}}, FinishReason: "tool_calls"}, nil
		default:
			return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
		}
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Dial: dial.dial}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	results := toolResults(comp.Requests()[2])
	if len(results) != 2 || results[0] != "ok" || results[1] != "ok" {
		t.Fatalf("tool results = %q, want both ok", results)
	}
	if got := dial.Dials(); got != 2 {
		t.Fatalf("dials = %d, want 2", got)
	}
}

func TestToolServerKilledDuringCall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		readOnly  bool
		want      string
		wantCalls []string
	}{
		{name: "a read is repeated", readOnly: true, want: "ok", wantCalls: []string{"read", "read", "read"}},
		{name: "a write is not repeated", readOnly: false, want: "check whether the call took effect", wantCalls: []string{"write", "read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := &fakeMCP{tools: append(testTools(), mcp.Tool{Name: "write", InputSchema: json.RawMessage(`{"type":"object"}`)})}
			var served mcp.Handler = handler
			if tc.readOnly {
				served = readsOnly{handler}
			}
			dial := &killableDial{handler: served}
			handler.hook = func(ctx context.Context, _ string, _ json.RawMessage) (mcp.Result, error) {
				if len(handler.Calls()) == 1 {
					go dial.killServer()
					<-ctx.Done()
					return mcp.Result{}, ctx.Err()
				}
				return mcp.Result{Text: "ok"}, nil
			}
			comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
				if n == 1 {
					name := "write"
					if tc.readOnly {
						name = "read"
					}
					return llm.ChatResponse{ToolCalls: []llm.ToolCall{{ID: "1", Name: name, Arguments: `{}`}}, FinishReason: "tool_calls"}, nil
				}
				if n == 2 {
					return llm.ChatResponse{ToolCalls: []llm.ToolCall{{ID: "2", Name: "read", Arguments: `{"path":"verify"}`}}, FinishReason: "tool_calls"}, nil
				}
				return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
			}}
			rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Dial: dial.dial}, served)
			session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
				t.Fatal(err)
			}
			results := toolResults(comp.Requests()[2])
			if len(results) != 2 || results[1] != "ok" || (tc.readOnly && results[0] != tc.want) || !strings.Contains(results[0], tc.want) {
				t.Fatalf("tool results = %q, want %q", results, tc.want)
			}
			if calls := handler.Calls(); !slices.Equal(calls, tc.wantCalls) || dial.Dials() != 2 {
				t.Fatalf("calls = %q, dials = %d, want %q over two connections", calls, dial.Dials(), tc.wantCalls)
			}
		})
	}
}

// readsOnly says every tool of its handler only reads.
type readsOnly struct{ *fakeMCP }

func (readsOnly) Parallel(string) bool { return true }
