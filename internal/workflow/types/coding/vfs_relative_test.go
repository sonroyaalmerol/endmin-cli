package coding_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// TestWorkflowToolsResolveRelativePathsInTheStore pins that the workflow_*
// tools read a relative path from the workflow store, the only place they can
// read, rather than from the project where it can never exist. Models drop
// the store prefix from the kickoff paths, and each such read used to fail.
func TestWorkflowToolsResolveRelativePathsInTheStore(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	contract := e.store.ContractPath(workflow.StageResearch)
	task := filepath.Join(e.store.RunDir(id), "task.md")
	for _, absolute := range []string{contract, task} {
		relative, err := filepath.Rel(e.store.Workspace(), absolute)
		must(t, err)
		res, err := e.execute(coding.ToolWorkflowRead, fmt.Sprintf(`{"path":%q}`, relative))
		if err != nil {
			t.Fatalf("workflow_read(%s) failed: %v; want the store file %s", relative, err, absolute)
		}
		if want := e.readFile(absolute); res.Text != want {
			t.Fatalf("workflow_read(%s) = %q, want the store file %q", relative, res.Text, want)
		}
	}
	runDir, err := filepath.Rel(e.store.Workspace(), e.store.RunDir(id))
	must(t, err)
	res, err := e.execute(coding.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, runDir))
	if err != nil {
		t.Fatalf("workflow_ls(%s) failed: %v; want the run directory listing", runDir, err)
	}
	if !strings.Contains(res.Text, "task.md") {
		t.Fatalf("workflow_ls(%s) = %q, want it to list task.md", runDir, res.Text)
	}
}
