package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// meeting lets its callers go once all of them have arrived, which only
// overlapping calls can manage.
type meeting struct {
	wg sync.WaitGroup
}

func newMeeting(n int) *meeting {
	m := &meeting{}
	m.wg.Add(n)
	return m
}

func (m *meeting) attend(ctx context.Context) error {
	m.wg.Done()
	all := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(all)
	}()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case <-all:
		return nil
	case <-ctx.Done():
		return errors.New("the calls did not overlap")
	}
}

func TestRunCallsKeepsOrderAroundCallsThatRunAlone(t *testing.T) {
	// r may overlap, W may not.
	kinds := "rrWWrrrW"
	var (
		mu       sync.Mutex
		finished []int
		running  atomic.Int32
	)
	llm.RunCalls(len(kinds), func(i int) bool { return kinds[i] == 'r' }, func(i int) bool {
		now := running.Add(1)
		defer running.Add(-1)
		if kinds[i] == 'W' && now != 1 {
			t.Errorf("call %d overlapped with another", i)
		}
		mu.Lock()
		defer mu.Unlock()
		if kinds[i] == 'W' && len(finished) != i {
			t.Errorf("call %d started after %v", i, finished)
		}
		finished = append(finished, i)
		return true
	})
	slices.Sort(finished)
	if !slices.Equal(finished, []int{0, 1, 2, 3, 4, 5, 6, 7}) {
		t.Fatalf("finished = %v", finished)
	}
}

func TestRunCallsStops(t *testing.T) {
	ran := 0
	llm.RunCalls(4, func(int) bool { return false }, func(i int) bool { ran++; return i < 1 })
	if ran != 2 {
		t.Fatalf("ran %d calls, want 2", ran)
	}
}

func toolsReply(calls ...[2]string) string {
	parts := make([]string, len(calls))
	for i, call := range calls {
		parts[i] = fmt.Sprintf(`{"id":"c%d","type":"function","function":{"name":%q,"arguments":%q}}`, i, call[0], call[1])
	}
	return `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[` + strings.Join(parts, ",") + `]},"finish_reason":"tool_calls"}]}`
}

func TestLoopRunsReadsOfOneTurnTogether(t *testing.T) {
	reads := newMeeting(3)
	var changes, inEvent atomic.Int32
	look := llm.Tool{
		ToolSpec: llm.ToolSpec{Name: "look", Parameters: json.RawMessage(`{"type":"object"}`)},
		Parallel: true,
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if changes.Load() != 0 {
				return "", errors.New("a read overtook the change before it")
			}
			return "saw " + string(args), reads.attend(ctx)
		},
	}
	change := llm.Tool{
		ToolSpec: llm.ToolSpec{Name: "change", Parameters: json.RawMessage(`{"type":"object"}`)},
		Run: func(context.Context, json.RawMessage) (string, error) {
			changes.Add(1)
			return "changed", nil
		},
	}
	s, srv := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolsReply([2]string{"look", `{"n":1}`}, [2]string{"look", `{"n":2}`}, [2]string{"look", `{"n":3}`}, [2]string{"change", `{}`})
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, srv.URL, t.TempDir(), spec.StageDiscover, func(l *llm.Loop) {
		l.Tools = []llm.Tool{look, change}
		l.Builtins = []string{}
		l.OnEvent = func(llm.LoopEvent) {
			if inEvent.Add(1) != 1 {
				t.Error("two events at once")
			}
			inEvent.Add(-1)
		}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{`saw {"n":1}`, `saw {"n":2}`, `saw {"n":3}`, "changed"}
	if got := toolMessages(t, s.request(1)); !slices.Equal(got, want) {
		t.Fatalf("results = %q, want %q", got, want)
	}
}

type parallelHandler struct {
	*fakeHandler
}

func (parallelHandler) Parallel(name string) bool { return strings.HasPrefix(name, "read") }

func TestMCPServerOverlapsReadsOnly(t *testing.T) {
	reads := newMeeting(2)
	var running atomic.Int32
	handler := parallelHandler{&fakeHandler{
		tools: []llm.MCPTool{{Name: "read"}, {Name: "write"}},
		ctxFunc: func(ctx context.Context, c call, _ func(string)) (llm.MCPResult, error) {
			now := running.Add(1)
			defer running.Add(-1)
			if c.Name == "write" {
				if now != 1 {
					return llm.MCPResult{}, errors.New("the write overlapped")
				}
				return llm.MCPResult{Text: "written"}, nil
			}
			return llm.MCPResult{Text: "read"}, reads.attend(ctx)
		},
	}}
	conn := newConn(t, handler)
	tools, err := conn.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !tools[0].Annotations.ReadOnly || tools[1].Annotations.ReadOnly {
		t.Fatalf("annotations = %+v", tools)
	}
	got := mcpServe(t, handler,
		line(1, "tools/call", map[string]any{"name": "write"}),
		line(2, "tools/call", map[string]any{"name": "read"}),
		line(3, "tools/call", map[string]any{"name": "read"}),
		line(4, "tools/call", map[string]any{"name": "write"}),
	)
	if len(got) != 4 {
		t.Fatalf("replies = %+v", got)
	}
	for _, reply := range got {
		if text := string(reply.Result); !strings.Contains(text, "read") && !strings.Contains(text, "written") || strings.Contains(text, "isError") {
			t.Errorf("reply %s = %s", reply.ID, text)
		}
	}
}

func TestStreamSeparatesCallsThatShareAnIndex(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = sseReply(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"read","arguments":"{\"path\":\"a\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_b","function":{"name":"read","arguments":"{\"path\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"b\"}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	client, _ := testClient(t, hts.URL, nil)
	response, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.ToolCalls) != 2 || response.ToolCalls[0].Arguments != `{"path":"a"}` || response.ToolCalls[1].Arguments != `{"path":"b"}` {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
}
