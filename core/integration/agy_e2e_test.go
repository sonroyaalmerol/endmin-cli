package integration_test

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestAgyResearchTurn(t *testing.T) {
	if os.Getenv("ENDMIN_E2E") != "1" {
		t.Skip("set ENDMIN_E2E=1 to run against the real agy acp")
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the repository root")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	bin := filepath.Join(t.TempDir(), "endmin")
	build := exec.Command("go", "build", "-o", bin, "./cmd/endmin")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build endmin: %v: %s", err, out)
	}

	cwd := testkit.GitRepo(t)

	c, err := core.New(
		core.WithAgentDir(t.TempDir()),
		core.WithAgyPath("agy"),
		core.WithBridgeCommand(core.BridgeCommand{Path: bin, Args: []string{"mcp-bridge"}}),
		core.WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))),
	)
	must.OK(t, err)
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	run, err := c.StartRun(context.Background(), core.Task{Text: "Create a file named research.md with one sentence about the weather.", Cwd: cwd})
	must.OK(t, err)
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
