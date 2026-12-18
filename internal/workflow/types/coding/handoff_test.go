package coding_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestHandoffRejectsInvalidOutput(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"advance"}`)
	must(t, err)
	if !res.IsError || res.Terminate {
		t.Fatalf("invalid handoff = %+v, want an error result that keeps the turn open", res)
	}
	for _, want := range []string{
		`missing heading "Evidence"`,
		"Required ## headings: Findings, Evidence, Open questions",
		"Allowed outcomes: advance, fast, done, blocked",
	} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("rejection text = %q, want %q", res.Text, want)
		}
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, 0)); !os.IsNotExist(err) {
		t.Fatalf("a rejected handoff must not write the output: %v", err)
	}
	if st := e.readState(id); st.Outcome != "" {
		t.Fatalf("a rejected handoff must not record an outcome: %+v", st)
	}
}

func TestFastResearchRejectionListsPlanHeading(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	doc := handoffMarkdown(t, workflow.StageResearch, "# Findings")
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"fast"}`, doc))
	must(t, err)
	if !res.IsError || res.Terminate {
		t.Fatalf("fast handoff without a plan = %+v, want a rejection", res)
	}
	for _, want := range []string{
		`missing heading "Plan"`,
		"Required ## headings: Findings, Evidence, Open questions, Plan",
	} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("rejection text = %q, want %q", res.Text, want)
		}
	}
}

func TestHandoffRejectBudget(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	for attempt := 1; attempt <= 5; attempt++ {
		res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"advance"}`)
		if attempt < 5 {
			must(t, err)
			if !res.IsError {
				t.Fatalf("attempt %d = %+v, want a rejection", attempt, res)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), workflow.ErrHandoffBudget) {
			t.Fatalf("fifth rejection error = %v, want the handoff budget", err)
		}
	}
}

func TestHandoffRepairThenRecovery(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.settle()
	e.expectMessage("/workflow-next --auto", true)
	if got := len(e.messages()) - base; got != 3 {
		t.Fatalf("repair messages = %d, want 2 repairs and the advance", got)
	}
	st := e.readState(id)
	if st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("state = %+v, want a synthetic blocked handoff", st)
	}
	body := e.readFile(e.store.ArtifactPath(id, 0))
	if !strings.Contains(body, coding.SyntheticBlockedBody) {
		t.Fatalf("research.md = %q", body)
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	e.expectNotify("info", "Research was blocked. Starting recovery pass 1 in Research.")
	if st := e.readState(id); st.Stage != workflow.StageResearch || st.Recoveries != 1 {
		t.Fatalf("state after recovery = %+v", st)
	}
	e.beginStage()
	for range 2 {
		e.settle()
		e.expectMessage(e.repairMessage(), false)
	}
	quiet := len(e.messages())
	e.settle()
	if len(e.messages()) != quiet {
		t.Fatalf("a failed recovery pass must not start another stage: %+v", e.messages()[quiet:])
	}
	st = e.readState(id)
	if !st.Escalated {
		t.Fatalf("a failed recovery pass must halt the run: %+v", st)
	}
	if st.Stage != workflow.StageResearch || st.Recoveries != 1 {
		t.Fatalf("halted state = %+v", st)
	}
	e.expectStatus("Endmin " + id + ": needs operator guidance")
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyHaltWithoutHandoffFmt, e.store.ArtifactPath(id, 0)))
}

func TestHandoffRepairsAreScopedToTheStageAttempt(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.settle()
	if st := e.readState(id); st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("state = %+v, want a synthetic blocked handoff", st)
	}
	e.nextAuto()
	e.expectNotify("info", "Research was blocked. Starting recovery pass 1 in Research.")
	e.beginStage()
	saved := e.readState(id)
	for range 3 {
		e.fake.AppendEntry(workflow.HandoffRepairType, map[string]any{"id": id, "stage": saved.Stage, "attempt": saved.Attempt - 1})
	}
	e.fake.AppendEntry(workflow.HandoffRepairType, map[string]any{"id": id, "stage": saved.Stage})
	for range 2 {
		e.settle()
		e.expectMessage(e.repairMessage(), false)
	}
	quiet := len(e.messages())
	e.settle()
	if len(e.messages()) != quiet {
		t.Fatalf("old repairs must not consume the new attempt's budget: %+v", e.messages()[quiet:])
	}
	if st := e.readState(id); !st.Escalated {
		t.Fatalf("state after the exhausted attempt = %+v, want the halt", st)
	}
}

func TestAdvanceRequiresAcceptedOutput(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.advanceWithReceipt("advance")
		if err := e.store.Remove(e.store.ArtifactPath(id, 0)); err != nil {
			t.Fatal(err)
		}
		e.nextAuto()
		e.expectNotify("warning", "Cannot advance the workflow: pipeline: no accepted output: research")
		if st := e.readState(id); st.Outcome != "" || st.Stage != workflow.StageResearch {
			t.Fatalf("state after a refused advance = %+v", st)
		}
		e.expectMessage(e.repairMessage(), false)
	})
	t.Run("corrupt file", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.advanceWithReceipt("advance")
		if err := e.store.WriteFile(e.store.ArtifactPath(id, 0), []byte("no headings here\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		e.nextAuto()
		if got := e.lastNotify(); got.Level != "warning" || !strings.Contains(got.Message, "Cannot advance the workflow: pipeline: invalid output: research") {
			t.Fatalf("notify = %+v", got)
		}
		if st := e.readState(id); st.Outcome != "" {
			t.Fatalf("state = %+v, want the stage re-opened", st)
		}
		e.expectMessage(e.repairMessage(), false)
	})
}

func TestDescribeNarrowsHandoffOutcomes(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	if got := handoffEnum(t, e.engine.Describe()); !equalStrings(got, []string{"advance", "fast", "done", "blocked"}) {
		t.Fatalf("research outcome enum = %v", got)
	}
	e.advanceTo(workflow.StageDesign)
	if got := handoffEnum(t, e.engine.Describe()); !equalStrings(got, []string{"advance", "blocked"}) {
		t.Fatalf("design outcome enum = %v", got)
	}
	e.advanceTo(workflow.StageExecute)
	outcome := handoffOutcome(t, e.engine.Describe())
	if !equalStrings(outcome.Enum, []string{"done", "blocked"}) {
		t.Fatalf("execute outcome enum = %v", outcome.Enum)
	}
	if strings.Contains(outcome.Description, "advance") {
		t.Fatalf("execute outcome description = %q", outcome.Description)
	}
	if !strings.Contains(outcome.Description, "done") || !strings.Contains(outcome.Description, "blocked") {
		t.Fatalf("execute outcome description = %q", outcome.Description)
	}
}

func TestMissingHandoffEmitsTheSyntheticMarkdown(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	for range 3 {
		e.settle()
	}
	accepted := lastOutputAccepted(t, e)
	if accepted.Stage != string(workflow.Stages[workflow.StageResearch].Name) {
		t.Fatalf("accepted stage = %q", accepted.Stage)
	}
	if accepted.Outcome != string(workflow.OutcomeBlocked) {
		t.Fatalf("accepted outcome = %q", accepted.Outcome)
	}
	path := e.store.ArtifactPath(id, workflow.StageResearch)
	if accepted.Path != path {
		t.Fatalf("accepted path = %q, want %q", accepted.Path, path)
	}
	if !strings.Contains(accepted.Markdown, coding.SyntheticBlockedBody) {
		t.Fatalf("accepted markdown = %q, want the synthetic body", accepted.Markdown)
	}
	if body := e.readFile(path); accepted.Markdown != strings.TrimSpace(body) {
		t.Fatalf("accepted markdown = %q, want the saved handoff %q", accepted.Markdown, strings.TrimSpace(body))
	}
}

func lastOutputAccepted(t *testing.T, e *env) coding.OutputAcceptedData {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, v := range slices.Backward(e.events) {
		if v.Kind != coding.EventOutputAccepted {
			continue
		}
		data, ok := v.Data.(coding.OutputAcceptedData)
		if !ok {
			t.Fatalf("output_accepted data = %T", v.Data)
		}
		return data
	}
	t.Fatal("no output_accepted event")
	return coding.OutputAcceptedData{}
}

func handoffOutcome(t *testing.T, desc adapter.Description) schema {
	t.Helper()
	for _, spec := range desc.Tools {
		if spec.Name != "workflow_handoff" {
			continue
		}
		return parseSchema(t, spec.Parameters).Properties["outcome"]
	}
	t.Fatal("workflow_handoff missing from the description")
	return schema{}
}

func handoffEnum(t *testing.T, desc adapter.Description) []string {
	t.Helper()
	return handoffOutcome(t, desc).Enum
}

func equalStrings(a, b []string) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}

func TestWorkflowHandoffReadResolvesStagesByName(t *testing.T) {
	e := newEnv(t)
	if _, err := e.execute("workflow_handoff_read", `{}`); err == nil {
		t.Fatal("read a handoff with no active stage")
	}
	e.startResearch(startPrompt)
	if _, err := e.execute("workflow_handoff_read", `{}`); err == nil || err.Error() != coding.ErrNoHandoffYet {
		t.Fatalf("research default = %v, want %q", err, coding.ErrNoHandoffYet)
	}
	e.advanceTo(workflow.StagePlan)
	latest, err := e.execute("workflow_handoff_read", `{}`)
	if err != nil || !strings.Contains(latest.Text, "Handoff design") {
		t.Fatalf("default = %+v, %v; want the design handoff", latest, err)
	}
	research, err := e.execute("workflow_handoff_read", `{"stage":"research"}`)
	if err != nil || !strings.Contains(research.Text, "Handoff research") {
		t.Fatalf("research = %+v, %v", research, err)
	}
	if _, err := e.execute("workflow_handoff_read", `{"stage":"review"}`); err == nil {
		t.Fatal("an unknown stage was accepted")
	}
}

func TestSavedHandoffDropsQueuedSteering(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	before := e.fake.SteeringDrops
	e.advanceWithReceipt("advance")
	if e.fake.SteeringDrops == before {
		t.Fatal("a saved handoff must drop the steering queued for its stage")
	}
}
