package coding_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func TestTheHandoverTellsTheNextWorkflowWhatTheRunDid(t *testing.T) {
	e := newEnv(t)
	if text := e.engine.Handover(t.Context()); text != "" {
		t.Fatalf("a session without a run hands over %q", text)
	}
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	text := e.engine.Handover(t.Context())
	for _, want := range []string{"Coding run " + id, e.store.RunDir(id), "stopped in its Execute stage", "Task:", "What its Plan stage handed on"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the handover lacks %q:\n%s", want, text)
		}
	}
}
