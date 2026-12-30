package coding_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
)

func TestHandoffReadTakesTheStageFolderName(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	must.OK(t, e.store.WriteFile(e.store.ArtifactPath(id, workflow.StageResearch), []byte("## Findings\n\n- saved\n"), 0o600))
	byName, err := e.execute(memorytool.HandoffName, `{"stage":"research"}`)
	must.OK(t, err)
	byFolder, err := e.execute(memorytool.HandoffName, `{"stage":"01_research"}`)
	if err != nil {
		t.Fatalf("mem_handoff_get 01_research failed: %v; want the research handoff", err)
	}
	if byFolder.Text != byName.Text {
		t.Fatalf("mem_handoff_get 01_research = %q, want what research gives: %q", byFolder.Text, byName.Text)
	}
}
