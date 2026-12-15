package endmin_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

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
