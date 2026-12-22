//go:build unix

package toolloop_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

func workspaceTool(t *testing.T, root, name string, opts ...toolloop.WorkspaceOption) toolloop.Tool {
	t.Helper()
	tools, err := toolloop.WorkspaceTools(root, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("no %s tool", name)
	return toolloop.Tool{}
}

func call(t *testing.T, tool toolloop.Tool, args map[string]any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tool.Run(t.Context(), raw)
}

func pidIn(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no pid in %s", path)
	return 0
}

func gone(pid int) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err == nil && strings.Contains(string(data), ") Z ") {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestABackgroundJobRunsUntilItIsStoppedWithEverythingItStarted(t *testing.T) {
	root := t.TempDir()
	jobs := toolloop.NewBackground()
	t.Cleanup(func() { _ = jobs.Close() })
	tool := workspaceTool(t, root, toolloop.BackgroundToolName, toolloop.WithBackground(jobs))

	out, err := call(t, tool, map[string]any{"action": "start", "command": "setsid sh -c 'echo $$ > child; exec sleep 300' & echo listening; exec sleep 300", "until": "listening"})
	if err != nil || !strings.Contains(out, "job bg1: running") || !strings.Contains(out, "listening") {
		t.Fatalf("start = %q, %v", out, err)
	}
	child := pidIn(t, filepath.Join(root, "child"))
	if out, err = call(t, tool, map[string]any{"action": "output", "id": "bg1"}); err != nil || !strings.Contains(out, "(no new output)") {
		t.Fatalf("output = %q, %v", out, err)
	}
	if out, err = call(t, tool, map[string]any{"action": "list"}); err != nil || !strings.Contains(out, "bg1: running") {
		t.Fatalf("list = %q, %v", out, err)
	}
	if out, err = call(t, tool, map[string]any{"action": "stop", "id": "bg1"}); err != nil || !strings.Contains(out, "stopped") {
		t.Fatalf("stop = %q, %v", out, err)
	}
	if !gone(child) {
		t.Fatalf("the process the job started, %d, still runs", child)
	}
	if _, err = call(t, tool, map[string]any{"action": "output", "id": "bg1"}); err == nil {
		t.Fatal("a stopped job is still listed")
	}
}

func TestABackgroundJobThatExitsSaysSoAndTheSessionEndStopsTheRest(t *testing.T) {
	root := t.TempDir()
	jobs := toolloop.NewBackground()
	tool := workspaceTool(t, root, toolloop.BackgroundToolName, toolloop.WithBackground(jobs))

	out, err := call(t, tool, map[string]any{"action": "start", "command": "echo boom; exit 3", "until": "never printed"})
	if err != nil || !strings.Contains(out, "exited with code 3") || !strings.Contains(out, "boom") {
		t.Fatalf("start = %q, %v", out, err)
	}
	if _, err = call(t, tool, map[string]any{"action": "start", "command": "echo $$ > server; exec sleep 300", "timeoutMs": 100}); err != nil {
		t.Fatal(err)
	}
	server := pidIn(t, filepath.Join(root, "server"))
	if err := jobs.Close(); err != nil {
		t.Fatal(err)
	}
	if !gone(server) {
		t.Fatalf("the job %d outlived its session", server)
	}
	if _, err = call(t, tool, map[string]any{"action": "start", "command": "true"}); err == nil {
		t.Fatal("a job started after its session ended")
	}
}

func TestABackgroundPythonJobShowsItsOutputAsItPrints(t *testing.T) {
	jobs := toolloop.NewBackground()
	t.Cleanup(func() { _ = jobs.Close() })
	tool := workspaceTool(t, t.TempDir(), toolloop.BackgroundToolName, toolloop.WithBackground(jobs))
	out, err := call(t, tool, map[string]any{"action": "start", "command": "python3 -c 'import time; print(\"ready\"); time.sleep(300)'", "until": "ready", "timeoutMs": 10000})
	if err != nil || !strings.Contains(out, "running") || !strings.Contains(out, "ready") {
		t.Fatalf("start = %q, %v", out, err)
	}
}

func TestBashRefusesToDetachAProcessAndNamesTheBackgroundTool(t *testing.T) {
	bash := workspaceTool(t, t.TempDir(), toolloop.BashToolName)
	for _, command := range []string{"npm run dev &", "nohup ./server", "setsid -f ./server", "./server & disown"} {
		if _, err := call(t, bash, map[string]any{"command": command}); err == nil || !strings.Contains(err.Error(), toolloop.BackgroundToolName) {
			t.Errorf("%q: %v", command, err)
		}
	}
	if out, err := call(t, bash, map[string]any{"command": "echo a & echo b & wait"}); err != nil || !strings.Contains(out, "exit code: 0") {
		t.Fatalf("commands run side by side and awaited were refused: %q, %v", out, err)
	}
}

// A container the engine keeps after the command ends is refused in bash
// and in background, naming lease_start.
func TestDetachedContainersAreRefusedForALease(t *testing.T) {
	dir := t.TempDir()
	bash := workspaceTool(t, dir, toolloop.BashToolName)
	jobs := toolloop.NewBackground()
	t.Cleanup(func() {
		if err := jobs.Close(); err != nil {
			t.Error(err)
		}
	})
	background := workspaceTool(t, dir, toolloop.BackgroundToolName, toolloop.WithBackground(jobs))
	for _, command := range []string{"docker run -d --name pg postgres:16", "docker compose up -d"} {
		if _, err := call(t, bash, map[string]any{"command": command}); err == nil || !strings.Contains(err.Error(), "lease_start") {
			t.Errorf("bash %q: %v", command, err)
		}
		if _, err := call(t, background, map[string]any{"action": "start", "command": command}); err == nil || !strings.Contains(err.Error(), "lease_start") {
			t.Errorf("background %q: %v", command, err)
		}
	}
}

func TestWorkspaceCommandsStayOutOfAgentSettingsAndUseHarnessWorkers(t *testing.T) {
	root, agent := t.TempDir(), t.TempDir()
	db := filepath.Join(agent, "settings.db")
	if err := os.WriteFile(db, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(db, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	jobs := toolloop.NewBackground()
	t.Cleanup(func() {
		if err := jobs.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{toolloop.BashToolName, toolloop.BackgroundToolName, toolloop.WaitUntilToolName} {
		tool := workspaceTool(t, root, name, toolloop.WithBackground(jobs), toolloop.WithAgentDir(agent))
		reasons := map[string]string{
			"env /dummy/agy --help":                   "harness runs agy",
			"sh -c 'agy --version'":                   "harness runs agy",
			"strings " + db:                           "settings database",
			"cat < " + db + "-wal":                    "settings database",
			"cd " + agent + " && strings settings.db": "settings database",
			"strings ./link":                          "settings database",
			"cat \"$ENDMIN_DIR/settings.db\"":         "settings database",
		}
		if name == toolloop.WaitUntilToolName {
			reasons["env /dummy/agy --help"] = toolloop.ErrWaitReadOnly.Error()
			reasons["sh -c 'agy --version'"] = toolloop.ErrWaitReadOnly.Error()
		}
		for cmd, reason := range reasons {
			args := map[string]any{"command": cmd}
			if name == toolloop.BackgroundToolName {
				args["action"] = "start"
			}
			if _, err := call(t, tool, args); err == nil || !strings.Contains(err.Error(), reason) {
				t.Errorf("%s %q: %v", name, cmd, err)
			}
		}
	}
	bash := workspaceTool(t, root, toolloop.BashToolName, toolloop.WithAgentDir(agent))
	if _, err := call(t, bash, map[string]any{"command": "echo agy settings.db"}); err != nil {
		t.Fatal(err)
	}
}
