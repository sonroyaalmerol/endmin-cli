package e2e_test

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/core"
	"github.com/sonroyaalmerol/snry-agy/workflow"
)

func TestAgyResearchTurn(t *testing.T) {
	if os.Getenv("SNRY_AGY_E2E") != "1" {
		t.Skip("set SNRY_AGY_E2E=1 to run against the real agy acp")
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the repository root")
	}
	root := filepath.Dir(filepath.Dir(file))
	bin := filepath.Join(t.TempDir(), "snry-agy")
	build := exec.Command("go", "build", "-o", bin, "./cmd/snry-agy")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build snry-agy: %v: %s", err, out)
	}

	cwd := t.TempDir()
	git(t, cwd, "init", "-q")
	git(t, cwd, "-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "init")

	c, err := core.New(
		core.WithAgentDir(t.TempDir()),
		core.WithAgyPath("agy"),
		core.WithBridgeCommand(workflow.BridgeCommand{Path: bin, Args: []string{"mcp-bridge"}}),
		core.WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	run, err := c.StartRun(context.Background(), core.Task{Text: "Create a file named research.md with one sentence about the weather.", Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = run.Close(context.Background()) })

	deadline := time.After(5 * time.Minute)
	for {
		select {
		case event, ok := <-run.Events():
			if !ok {
				t.Fatal("event stream closed before the research turn ended")
			}
			t.Logf("event %s %+v", event.Type, event.Data)
			if event.Type == "turn_end" {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for the research turn_end")
		}
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
