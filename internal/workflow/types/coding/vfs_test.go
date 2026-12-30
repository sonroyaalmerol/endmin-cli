package coding_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func TestVirtualFilesServeTheKickoffPaths(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	taskPath := filepath.Join(e.store.RunDir(id), "task.md")
	other := filepath.Join(e.store.RunsDir(), "run-other1", "task.md")
	must.OK(t, e.store.WriteFile(other, []byte("private"), 0600))
	root, files := e.engine.RunFiles()
	for _, path := range []string{taskPath, e.store.ContractPath(workflow.StageResearch), other, filepath.Join(e.store.RunDir(id), "cwd.txt"), filepath.Join(e.store.RunDir(id), "state.json")} {
		rel, err := filepath.Rel(root, path)
		must.OK(t, err)
		data, err := fs.ReadFile(files, filepath.ToSlash(rel))
		if path == taskPath || path == e.store.ContractPath(workflow.StageResearch) {
			must.OK(t, err)
			if string(data) != e.readFile(path) {
				t.Errorf("wrong content for %s", path)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("private path %s: %v", path, err)
		}
	}
	entries, err := fs.ReadDir(files, "runs/"+id)
	must.OK(t, err)
	found := false
	for _, entry := range entries {
		switch entry.Name() {
		case "task.md":
			found = true
		case "cwd.txt", "state.json":
			t.Errorf("private entry %s", entry.Name())
		}
	}
	if !found {
		t.Fatal("missing task.md")
	}
	blk, _ := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "write", Input: map[string]any{"path": taskPath}})
	if blk == nil || !blk.Block || blk.Reason != workflow.ErrNativeVirtual {
		t.Fatalf("native write(run file) = %+v, want %q", blk, workflow.ErrNativeVirtual)
	}
}

const (
	helperEnv       = "__ENDMIN_CODING_HELPER"
	closeStdioSleep = "close-stdio-sleep"
)

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == closeStdioSleep {
		if err := errors.Join(os.Stdout.Close(), os.Stderr.Close()); err != nil {
			os.Exit(1)
		}
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestExecRunnerKillsAfterStdioClosed(t *testing.T) {
	exe, err := os.Executable()
	must.OK(t, err)
	t.Setenv(helperEnv, closeStdioSleep)
	started := time.Now()
	res, err := execrun.Runner{}.Run(context.Background(), exe, nil, adapter.RunOpts{Timeout: 200 * time.Millisecond}, nil)
	must.OK(t, err)
	if !res.Killed || res.Code == 0 {
		t.Fatalf("result = %+v, want killed with nonzero code", res)
	}
	if elapsed := time.Since(started); elapsed > 30*time.Second {
		t.Fatalf("kill took %s", elapsed)
	}
}
