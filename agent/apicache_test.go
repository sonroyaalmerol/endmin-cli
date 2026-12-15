package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

const (
	cachedUsage   = `{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":80}}`
	uncachedUsage = `{"prompt_tokens":100,"completion_tokens":5}`
	maskedText    = "[earlier tool output compacted]"
	toolTurns     = 5
)

// fakeClock is a settable clock for the prompt-cache TTL.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// coldCacheSession runs a first prompt of toolTurns tool calls, each returning
// about 2k tokens, so the oldest results fall outside the verbatim window. Every
// response reports usage, cached or not, as given.
func coldCacheSession(t *testing.T, usage string) (*fakeCompleter, *agent.Session, *fakeClock) {
	t.Helper()
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= toolTurns {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
				Usage:        json.RawMessage(usage),
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop", Usage: json.RawMessage(usage)}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (llm.MCPResult, error) {
		return llm.MCPResult{Text: strings.Repeat("x", 8000)}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Now: clock.Now}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatalf("first prompt: %v", err)
	}
	return comp, session, clock
}

// lastRequestMasked reports whether the newest request replays any tool output
// as the compaction placeholder.
func lastRequestMasked(t *testing.T, comp *fakeCompleter) bool {
	t.Helper()
	requests := comp.Requests()
	for _, message := range requests[len(requests)-1].Messages {
		if message.Role == "tool" && message.Content == maskedText {
			return true
		}
	}
	return false
}

func TestColdPromptCacheMasksStaleToolOutput(t *testing.T) {
	comp, session, clock := coldCacheSession(t, cachedUsage)
	clock.advance(6 * time.Minute)
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("next")}); err != nil {
		t.Fatalf("second prompt: %v", err)
	}
	if !lastRequestMasked(t, comp) {
		t.Fatal("a request after the cache TTL still replays the stale tool output in full")
	}
	// The newest turns stay verbatim: only output outside the window is masked.
	requests := comp.Requests()
	last := requests[len(requests)-1].Messages
	verbatim := 0
	for _, message := range last {
		if message.Role == "tool" && message.Content != maskedText {
			verbatim++
		}
	}
	if verbatim == 0 {
		t.Fatalf("every tool result was masked, want the recent window kept: %+v", last)
	}
}

func TestWarmPromptCacheKeepsTheHistory(t *testing.T) {
	comp, session, clock := coldCacheSession(t, cachedUsage)
	clock.advance(time.Minute)
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("next")}); err != nil {
		t.Fatalf("second prompt: %v", err)
	}
	if lastRequestMasked(t, comp) {
		t.Fatal("a request inside the cache TTL rewrote the history and lost the cache hit")
	}
}

func TestUncachedProviderNeverMasksOnIdle(t *testing.T) {
	comp, session, clock := coldCacheSession(t, uncachedUsage)
	clock.advance(time.Hour)
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("next")}); err != nil {
		t.Fatalf("second prompt: %v", err)
	}
	if lastRequestMasked(t, comp) {
		t.Fatal("a provider that never reported a cache had its history masked on idle")
	}
}
