package coding_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// TestHandoffReadTakesTheStageFolderName pins that workflow_handoff_read takes
// a stage's folder name, such as 01_research, as well as its name: models
// copy it from the store paths they have seen.
func TestHandoffReadTakesTheStageFolderName(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	must(t, e.store.WriteFile(e.store.ArtifactPath(id, workflow.StageResearch), []byte("## Findings\n\n- saved\n"), 0o600))
	byName, err := e.execute(coding.ToolWorkflowHandoffRead, `{"stage":"research"}`)
	must(t, err)
	byFolder, err := e.execute(coding.ToolWorkflowHandoffRead, `{"stage":"01_research"}`)
	if err != nil {
		t.Fatalf("workflow_handoff_read 01_research failed: %v; want the research handoff", err)
	}
	if byFolder.Text != byName.Text {
		t.Fatalf("workflow_handoff_read 01_research = %q, want what research gives: %q", byFolder.Text, byName.Text)
	}
}
