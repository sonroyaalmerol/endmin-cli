package coding_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// A stage that calls another workflow waits for it, and carries on in a new
// session with how the call ended.
func TestAStageWaitsForTheWorkflowItCalledAndCarriesOn(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := adapter.Call{Workflow: "ops", Why: "the tests need a database", Brief: adapter.Brief{Task: "start postgres"}}
	checkpoint, err := e.engine.Suspend(e.ctx, call)
	must.OK(t, err)
	if checkpoint != "" || e.readState(id).Waiting != "ops" {
		t.Fatalf("checkpoint %q, state %+v", checkpoint, e.readState(id))
	}
	sent := len(e.messages())
	e.settle()
	if got := len(e.messages()); got != sent {
		t.Fatalf("the turn that ended with the call was taken for a stage without its handoff: %+v", e.lastMessage())
	}
	if e.engine.OnResume(e.ctx, adapter.ResumeEvent{}) {
		t.Fatal("a waiting run asked for a turn on resume")
	}
	if got := len(e.messages()); got != sent {
		t.Fatalf("resume restarted a waiting stage: %+v", e.lastMessage())
	}

	result := &adapter.Finished{Workflow: "ops", RunID: "ops-1", Outcome: adapter.OutcomeDone, Report: "postgres at localhost:5432", Changed: []string{"compose.yaml"}}
	must.OK(t, e.engine.Resume(e.ctx, adapter.Return{Workflow: "coding", RunID: id, Call: &call, Result: result}))
	if state := e.readState(id); state.Waiting != "" || state.Stage != workflow.StageResearch {
		t.Fatalf("state after resume = %+v", state)
	}
	note, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), workflow.ReturnedNote))
	must.OK(t, err)
	for _, want := range []string{"the tests need a database", "postgres at localhost:5432", "compose.yaml"} {
		if !strings.Contains(string(note), want) {
			t.Fatalf("returned note lacks %q:\n%s", want, note)
		}
	}
	if marker := e.marker(); marker.ID != id || marker.Stage != workflow.StageResearch {
		t.Fatalf("marker = %+v", marker)
	}
	e.beginStage()
	if kickoff := e.lastMessage().Text; !strings.Contains(kickoff, workflow.KickoffReturnedFmt) || !strings.Contains(kickoff, "postgres at localhost:5432") {
		t.Fatalf("the stage's kickoff does not carry how the call ended:\n%s", kickoff)
	}
}

func TestAnOverRunCannotCarryOn(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	_, err := e.store.UpdateState(id, func(st *workflow.State) { st.Completed = true })
	must.OK(t, err)
	if err := e.engine.Resume(e.ctx, adapter.Return{RunID: id}); err == nil {
		t.Fatal("a completed run carried on")
	}
}

// A review still pending when the stage called another workflow holds after
// it, though the session that comes back has none of the stage's entries.
func TestAReturnedStageKeepsItsPendingReviewAndReceipts(t *testing.T) {
	e := newEnv(t)
	id := executeDone(t, e)
	_, err := e.store.UpdateState(id, func(st *workflow.State) {
		st.PassReviewPending = coding.PassReviewWaiting
		st.PassReviewFiles = []string{"file.go"}
		st.ImplementCalls = 5
	})
	must.OK(t, err)
	call := adapter.Call{Workflow: "ops", Brief: adapter.Brief{Task: "start postgres"}}
	_, err = e.engine.Suspend(e.ctx, call)
	must.OK(t, err)
	e.fake.Entries = nil
	must.OK(t, e.engine.Resume(e.ctx, adapter.Return{Workflow: "coding", RunID: id, Call: &call, Result: &adapter.Finished{Workflow: "ops", Outcome: adapter.OutcomeDone}}))
	st := e.readState(id)
	if st.PassReviewPending != coding.PassReviewWaiting || !slices.Equal(st.PassReviewFiles, []string{"file.go"}) || st.ImplementCalls != 5 || st.Waiting != "" || st.Receipts != nil {
		t.Fatalf("state after the call = %+v", st)
	}
	if !workflow.HasWorkerReceipt(e.fake, id, "implement") {
		t.Fatal("the stage lost its worker receipt")
	}
}
