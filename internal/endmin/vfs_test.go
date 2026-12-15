package endmin_test

import (
	"context"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVirtualFilesServeTheKickoffPaths(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	kickoff, err := e.store.Kickoff(id, workflow.StageResearch, nil)
	must(t, err)
	taskPath := filepath.Join(e.store.RunDir(id), "task.md")
	paths := []string{e.store.ContractPath(workflow.StageResearch), taskPath}
	for _, path := range paths {
		if !strings.Contains(kickoff, path) {
			t.Fatalf("kickoff %q does not name %s", kickoff, path)
		}
		want := e.readFile(path)
		res, err := e.execute(endmin.ToolWorkflowRead, fmt.Sprintf(`{"path":%q}`, path))
		must(t, err)
		if res.Text != want {
			t.Fatalf("workflow_read(%s) = %q, want %q", path, res.Text, want)
		}
		res, err = e.execute(endmin.ToolWorkflowRead, fmt.Sprintf(`{"path":%q,"offset":1,"limit":1}`, path))
		must(t, err)
		if first, _, _ := strings.Cut(want, "\n"); res.Text != first {
			t.Fatalf("workflow_read window(%s) = %q, want %q", path, res.Text, first)
		}
		blk, mutated := e.engine.OnToolCall(e.ctx, endmin.ToolCallEvent{ToolName: "read", Input: map[string]any{"path": path}})
		if mutated != nil || blk == nil || !blk.Block || !strings.Contains(blk.Reason, "workflow_read") {
			t.Fatalf("native read(%s) = %+v %v, want a block naming workflow_read", path, blk, mutated)
		}
	}

	task, err := e.store.ReadFile(taskPath)
	must(t, err)
	res, err := e.execute(endmin.ToolWorkflowRead, fmt.Sprintf(`{"path":%q,"offset":1,"limit":1}`, taskPath))
	must(t, err)
	if res.Text != strings.Split(string(task), "\n")[0] {
		t.Fatalf("workflow_read offset/limit = %q", res.Text)
	}

	res, err = e.execute(endmin.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, e.store.RunDir(id)))
	must(t, err)
	if !strings.Contains(res.Text, "task.md") {
		t.Fatalf("workflow_ls = %q", res.Text)
	}
	res, err = e.execute(endmin.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, e.store.RunDir(id)))
	must(t, err)
	if !strings.Contains(res.Text, "task.md") {
		t.Fatalf("workflow_ls = %q", res.Text)
	}
	if _, err := e.execute(endmin.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, e.store.Workspace())); err == nil || !strings.HasPrefix(err.Error(), workflow.ErrListResearchBlocked) {
		t.Fatalf("workflow_ls(workspace) = %v, want %q", err, workflow.ErrListResearchBlocked)
	}
	if _, err := e.execute(endmin.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, e.store.RunsDir())); err == nil || !strings.HasPrefix(err.Error(), workflow.ErrListResearchBlocked) {
		t.Fatalf("workflow_ls(runs) = %v, want %q", err, workflow.ErrListResearchBlocked)
	}
	res, err = e.execute(endmin.ToolWorkflowGrep, `{"pattern":"scheduler"}`)
	must(t, err)
	if !strings.Contains(res.Text, taskPath+":1:") {
		t.Fatalf("workflow_grep = %q", res.Text)
	}

	other := filepath.Join(e.store.RunsDir(), "run-other1", "task.md")
	must(t, e.store.WriteFile(other, []byte("scheduler secret of another run\n"), 0o600))
	otherNote := filepath.Join(e.store.RunsDir(), "run-other1", "01_research", "output", "research.md")
	must(t, e.store.WriteFile(otherNote, []byte("scheduler findings of another run\n"), 0o600))
	cwdNote, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "cwd.txt"))
	must(t, err)
	state, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "state.json"))
	must(t, err)
	res, err = e.execute(endmin.ToolWorkflowGrep, `{"pattern":"scheduler"}`)
	must(t, err)
	if strings.Contains(res.Text, "another run") {
		t.Fatalf("workflow_grep leaked another run: %q", res.Text)
	}
	for _, secret := range []string{string(cwdNote), string(state)} {
		if strings.Contains(res.Text, secret) {
			t.Fatalf("workflow_grep leaked a non-readable run file: %q", res.Text)
		}
	}
	res, err = e.execute(endmin.ToolWorkflowGrep, fmt.Sprintf(`{"pattern":"another run","path":%q}`, e.store.RunsDir()))
	must(t, err)
	if res.Text != "" {
		t.Fatalf("workflow_grep(runs) = %q, want no other-run matches", res.Text)
	}
	if _, err := e.execute(endmin.ToolWorkflowGrep, fmt.Sprintf(`{"pattern":"scheduler","path":%q}`, e.store.RunDir("run-other1"))); err == nil || !strings.HasPrefix(err.Error(), workflow.ErrListResearchBlocked) {
		t.Fatalf("workflow_grep(other run) = %v, want %q", err, workflow.ErrListResearchBlocked)
	}
	if _, err := e.execute(endmin.ToolWorkflowRead, fmt.Sprintf(`{"path":%q}`, other)); err == nil || !strings.HasPrefix(err.Error(), workflow.ErrReadResearchBlocked) {
		t.Fatalf("workflow_read(other run) = %v, want %q", err, workflow.ErrReadResearchBlocked)
	}
	_, err = e.execute(endmin.ToolWorkflowRead, fmt.Sprintf(`{"path":%q}`, filepath.Join(e.store.RunDir(id), "cwd.txt")))
	if err == nil || !strings.HasPrefix(err.Error(), workflow.ErrReadResearchBlocked) {
		t.Fatalf("workflow_read(cwd.txt) = %v, want %q", err, workflow.ErrReadResearchBlocked)
	}
	if _, err := e.execute(endmin.ToolWorkflowRead, `{"path":"/definitely/not/virtual.md"}`); err == nil || err.Error() != workflow.ErrReadNotExist {
		t.Fatalf("workflow_read(outside) = %v, want %q", err, workflow.ErrReadNotExist)
	}

	blk, _ := e.engine.OnToolCall(e.ctx, endmin.ToolCallEvent{ToolName: "write", Input: map[string]any{"path": taskPath}})
	if blk == nil || !blk.Block || blk.Reason != workflow.ErrNativeVirtual {
		t.Fatalf("native write(run file) = %+v, want %q", blk, workflow.ErrNativeVirtual)
	}
}

func TestStoreKeepsEveryRunFileOffDisk(t *testing.T) {
	e := newBareEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	e.handoff("# Blocked evidence", "blocked")
	e.nextAuto()
	e.beginStage()

	res, err := e.execute("workflow_control", `{"action":"jump","stage":"execute","brief":"Findings: use approach B"}`)
	must(t, err)
	if !res.Terminate {
		t.Fatalf("jump = %+v, want a terminating success", res)
	}
	e.nextAuto()
	e.beginStage()

	if _, err := os.Stat(filepath.Join(e.agentDir, "workflows", "workflow")); !os.IsNotExist(err) {
		t.Fatalf("the virtual workspace must not exist on disk: %v", err)
	}
	info, err := os.Stat(filepath.Join(e.agentDir, "workflow-store.db"))
	if err != nil || info.Size() == 0 {
		t.Fatalf("store database = %+v, %v", info, err)
	}

	for _, path := range []string{
		filepath.Join(e.store.RunDir(id), "task.md"),
		filepath.Join(e.store.RunDir(id), "cwd.txt"),
		filepath.Join(e.store.RunDir(id), "recovery-1.md"),
		e.store.ArtifactPath(id, workflow.StageResearch),
		e.store.ArtifactPath(id, workflow.StagePlan),
		e.store.ArtifactPath(id, workflow.StageExecute),
		e.store.ContractPath(workflow.StageExecute),
		filepath.Join(e.store.Workspace(), "workers", "review.md"),
	} {
		if _, err := e.store.Stat(path); err != nil {
			t.Fatalf("virtual file %s: %v", path, err)
		}
	}
	if got := e.readFile(e.store.ArtifactPath(id, workflow.StagePlan)); got != "Findings: use approach B\n" {
		t.Fatalf("plan seed = %q", got)
	}
}

func TestExecRunnerKillsAfterStdioClosed(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not found")
	}
	started := time.Now()
	res, err := endmin.ExecRunner{}.Run(context.Background(), "sh", []string{"-c", "exec >&- 2>&-; sleep 5"}, endmin.RunOpts{Timeout: 200 * time.Millisecond}, nil)
	workerMust(t, err)
	if !res.Killed || res.Code == 0 {
		t.Fatalf("result = %+v, want killed with nonzero code", res)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("kill took %s", elapsed)
	}
}

func TestExecRunnerStdin(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not found")
	}
	res, err := endmin.ExecRunner{}.Run(context.Background(), "sh", []string{"-c", "cat"}, endmin.RunOpts{Stdin: strings.NewReader("hello\n"), Timeout: 5 * time.Second}, nil)
	workerMust(t, err)
	if res.Code != 0 || res.Stdout != "hello\n" {
		t.Fatalf("result = %+v", res)
	}
}
