package core

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestRuntimeAgentDirMatchesDefault(t *testing.T) {
	t.Setenv("ENDMIN_DIR", filepath.Join(t.TempDir(), "state"))
	want, err := DefaultAgentDir()
	if err != nil {
		t.Fatal(err)
	}
	want, err = filepath.Abs(want)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	if c.opts.agentDir != want {
		t.Fatalf("core agent dir = %q, want %q", c.opts.agentDir, want)
	}
	runtimeStore := workflow.New(c.opts.agentDir)
	t.Cleanup(func() { _ = runtimeStore.Close() })
	commandStore := workflow.New(want)
	t.Cleanup(func() { _ = commandStore.Close() })
	if runtimeStore.AgentDir != commandStore.AgentDir {
		t.Fatalf("runtime store dir = %q, command store dir = %q", runtimeStore.AgentDir, commandStore.AgentDir)
	}
}
