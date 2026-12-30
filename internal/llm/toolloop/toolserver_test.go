package toolloop_test

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// slowTools answers after release is closed.
type slowTools struct {
	mcp.Handler
	release chan struct{}
}

func (s slowTools) Tools() []mcp.Tool { return nil }

func (s slowTools) Call(ctx context.Context, _ string, _ json.RawMessage, _ func(string)) (mcp.Result, error) {
	select {
	case <-s.release:
		return mcp.Result{Text: "finished"}, nil
	case <-ctx.Done():
		return mcp.Result{}, ctx.Err()
	}
}

func TestASlowCallGoesOnInTheBackground(t *testing.T) {
	slow := slowTools{release: make(chan struct{})}
	tools := toolloop.WithWaiting(t.Context(), slow, "wait", 20*time.Millisecond)
	call, cancel := context.WithCancel(t.Context())
	first, err := tools.Call(call, "test", nil, nil)
	cancel() // the agent is done with that call; the work is not
	if err != nil || !strings.Contains(first.Text, "still running as job") {
		t.Fatalf("first = %+v, %v", first, err)
	}
	job := regexp.MustCompile(`job (\w+)\.`).FindStringSubmatch(first.Text)[1]
	close(slow.release)
	second, err := tools.Call(t.Context(), "wait", json.RawMessage(`{"job":"`+job+`"}`), nil)
	if err != nil || second.Text != "finished" {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if again, err := tools.Call(t.Context(), "wait", json.RawMessage(`{"job":"`+job+`"}`), nil); err != nil || !again.IsError {
		t.Fatalf("again = %+v, %v", again, err)
	}
}

func TestAWorkerLoadsEveryToolEagerly(t *testing.T) {
	server, err := testLoop(t, "http://127.0.0.1:0", t.TempDir(), spec.StageImplement, nil).Serve()
	must.OK(t, err)
	tools := server.Tools()
	if len(tools) == 0 {
		t.Fatal("the worker has no tools")
	}
	for _, tool := range tools {
		if !tool.Meta.AlwaysLoad {
			t.Fatalf("worker tool %s is not loaded eagerly", tool.Name)
		}
	}
}
