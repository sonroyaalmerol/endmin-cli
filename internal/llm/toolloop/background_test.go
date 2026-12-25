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

func script(t *testing.T, root, name, body string) []string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(body+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"sh", "./" + name}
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

	out, err := call(t, tool, map[string]any{"action": "start", "argv": script(t, root, "serve.sh", "setsid sh -c 'echo $$ > child; exec sleep 300' & echo listening; exec sleep 300"), "until": "listening"})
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

	out, err := call(t, tool, map[string]any{"action": "start", "argv": script(t, root, "boom.sh", "echo boom; exit 3"), "until": "never printed"})
	if err != nil || !strings.Contains(out, "exited with code 3") || !strings.Contains(out, "boom") {
		t.Fatalf("start = %q, %v", out, err)
	}
	if _, err = call(t, tool, map[string]any{"action": "start", "argv": script(t, root, "server.sh", "echo $$ > server; exec sleep 300"), "timeoutMs": 100}); err != nil {
		t.Fatal(err)
	}
	server := pidIn(t, filepath.Join(root, "server"))
	if err := jobs.Close(); err != nil {
		t.Fatal(err)
	}
	if !gone(server) {
		t.Fatalf("the job %d outlived its session", server)
	}
	if _, err = call(t, tool, map[string]any{"action": "start", "argv": []string{"true"}}); err == nil {
		t.Fatal("a job started after its session ended")
	}
}

func TestABackgroundPythonJobShowsItsOutputAsItPrints(t *testing.T) {
	jobs := toolloop.NewBackground()
	t.Cleanup(func() { _ = jobs.Close() })
	tool := workspaceTool(t, t.TempDir(), toolloop.BackgroundToolName, toolloop.WithBackground(jobs))
	out, err := call(t, tool, map[string]any{"action": "start", "argv": []string{"python3", "-c", "import time; print('ready'); time.sleep(300)"}, "until": "ready", "timeoutMs": 10000})
	if err != nil || !strings.Contains(out, "running") || !strings.Contains(out, "ready") {
		t.Fatalf("start = %q, %v", out, err)
	}
}

func TestRunProgramRefusesToDetachAProcessAndNamesTheBackgroundTool(t *testing.T) {
	program := workspaceTool(t, t.TempDir(), toolloop.RunProgramToolName)
	for _, argv := range [][]string{{"nohup", "./server"}, {"setsid", "-f", "./server"}} {
		if _, err := call(t, program, map[string]any{"argv": argv}); err == nil || !strings.Contains(err.Error(), toolloop.BackgroundToolName) {
			t.Errorf("%q: %v", argv, err)
		}
	}
}

func TestDetachedContainersAreRefusedForALease(t *testing.T) {
	dir := t.TempDir()
	program := workspaceTool(t, dir, toolloop.RunProgramToolName)
	jobs := toolloop.NewBackground()
	t.Cleanup(func() {
		if err := jobs.Close(); err != nil {
			t.Error(err)
		}
	})
	background := workspaceTool(t, dir, toolloop.BackgroundToolName, toolloop.WithBackground(jobs))
	for _, argv := range [][]string{{"docker", "run", "-d", "--name", "pg", "postgres:16"}, {"docker", "compose", "up", "-d"}} {
		if _, err := call(t, program, map[string]any{"argv": argv}); err == nil || !strings.Contains(err.Error(), "lease_start") {
			t.Errorf("run_program %q: %v", argv, err)
		}
		if _, err := call(t, background, map[string]any{"action": "start", "argv": argv}); err == nil || !strings.Contains(err.Error(), "lease_start") {
			t.Errorf("background %q: %v", argv, err)
		}
	}
}

func TestWorkspaceProgramsStayOutOfAgentSettingsAndUseHarnessWorkers(t *testing.T) {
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
	refused := func(name string, args map[string]any, reason string) {
		tool := workspaceTool(t, root, name, toolloop.WithBackground(jobs), toolloop.WithAgentDir(agent))
		if _, err := call(t, tool, args); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%s %v: %v", name, args, err)
		}
	}
	for _, name := range []string{toolloop.RunProgramToolName, toolloop.BackgroundToolName} {
		for reason, argvs := range map[string][][]string{
			"harness runs agy":  {{"env", "/dummy/agy", "--help"}},
			"settings database": {{"strings", db}, {"cat", db + "-wal"}, {"strings", "./link"}},
		} {
			for _, argv := range argvs {
				args := map[string]any{"argv": argv}
				if name == toolloop.BackgroundToolName {
					args["action"] = "start"
				}
				refused(name, args, reason)
			}
		}
	}
	for command, reason := range map[string]string{
		"env /dummy/agy --help":                   toolloop.ErrWaitReadOnly.Error(),
		"sh -c 'agy --version'":                   toolloop.ErrWaitReadOnly.Error(),
		"strings " + db:                           "settings database",
		"cat < " + db + "-wal":                    "settings database",
		"cd " + agent + " && strings settings.db": "settings database",
		"strings ./link":                          "settings database",
		"cat \"$ENDMIN_DIR/settings.db\"":         "settings database",
	} {
		refused(toolloop.WaitUntilToolName, map[string]any{"command": command}, reason)
	}
	program := workspaceTool(t, root, toolloop.RunProgramToolName, toolloop.WithAgentDir(agent))
	if _, err := call(t, program, map[string]any{"argv": []string{"echo", "agy", "settings.db"}}); err != nil {
		t.Fatal(err)
	}
}
