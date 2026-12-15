package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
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

func TestHandoffAcceptsValidOutput(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	doc := handoffMarkdown(t, workflow.StageResearch, "# Findings")
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"advance"}`, doc))
	must(t, err)
	if res.IsError || !res.Terminate {
		t.Fatalf("valid handoff = %+v, want a terminating success", res)
	}
	path := e.store.ArtifactPath(id, 0)
	if got := e.readFile(path); got != doc+"\n" {
		t.Fatalf("research.md = %q", got)
	}
	if got := e.readFile(path + ".outcome"); got != "advance\n" {
		t.Fatalf("research.md.outcome = %q", got)
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeAdvance {
		t.Fatalf("state = %+v", st)
	}
}

func TestFastResearchOpensExecuteWithPlanSeed(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	doc := handoffMarkdown(t, workflow.StageResearch, "# Findings") + "\n\n## Plan\n\nEdit retry.go:44, then run go test ./internal/endmin/....\n"
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"fast"}`, doc))
	must(t, err)
	want := fmt.Sprintf("Handoff saved: %s. Stop now; endmin-cli applies outcome %q automatically when this turn settles.", e.store.ArtifactPath(id, workflow.StageResearch), workflow.OutcomeFast)
	if res.Text != want || !res.Terminate {
		t.Fatalf("handoff = %+v, want %q", res, want)
	}
	research := e.readFile(e.store.ArtifactPath(id, workflow.StageResearch))
	e.nextAuto()
	e.beginStage()
	if st := e.readState(id); st.Stage != workflow.StageExecute {
		t.Fatalf("stage after a fast Research handoff = %d, want Execute", st.Stage)
	}
	planPath := e.store.ArtifactPath(id, workflow.StagePlan)
	if got := e.readFile(planPath); got != research {
		t.Fatalf("plan.md = %q, want the research handoff %q", got, research)
	}
	if kickoff := e.lastMessage().Text; !strings.Contains(kickoff, planPath) {
		t.Fatalf("Execute kickoff = %q, want it to name %s", kickoff, planPath)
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
	if !strings.Contains(body, engine.SyntheticBlockedBody) {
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

func TestJumpBrief(t *testing.T) {
	t.Run("forward jump without brief", func(t *testing.T) {
		e := newEnv(t)
		e.startResearch(startPrompt)
		_, err := e.execute("workflow_control", `{"action":"jump","stage":"plan"}`)
		expectError(t, err, workflow.JumpNeedsBriefText(workflow.StagePlan))
	})
	t.Run("backward jump without brief", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.advanceTo(workflow.StagePlan)
		res, err := e.execute("workflow_control", `{"action":"jump","stage":"research"}`)
		must(t, err)
		if !res.Terminate {
			t.Fatalf("backward jump = %+v", res)
		}
		if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageResearch {
			t.Fatalf("state = %+v, want the jump", st)
		}
	})
	t.Run("forward jump stores the brief", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		_, err := e.execute("workflow_control", `{"action":"jump","stage":"plan","brief":"Findings: use approach B"}`)
		must(t, err)
		path := filepath.Join(e.store.RunDir(id), "00_brief", "output", "brief.md")
		if got := e.readFile(path); got != "Findings: use approach B\n" {
			t.Fatalf("brief.md = %q", got)
		}
		if got := e.readFile(path + ".outcome"); got != "advance\n" {
			t.Fatalf("brief.md.outcome = %q", got)
		}
	})
}

func TestStartAtLaterStageStoresBrief(t *testing.T) {
	e := newEnv(t)
	_, err := e.execute("workflow_start", `{"task":"Fix it","stage":"design","context":"   "}`)
	expectError(t, err, fmt.Sprintf(engine.NeedsContextFmt, workflow.Stages[workflow.StageDesign].Label))
	res, err := e.execute("workflow_start", `{"task":"Fix it","stage":"design","context":"  Findings from audit  "}`)
	must(t, err)
	if !res.Terminate {
		t.Fatalf("workflow_start = %+v", res)
	}
	e.settle()
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	id := e.runID()
	path := filepath.Join(e.store.RunDir(id), "00_brief", "output", "brief.md")
	if got := e.readFile(path); got != "Findings from audit\n" {
		t.Fatalf("brief.md = %q", got)
	}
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

func TestHandoffEmitsEvents(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var kinds []string
	var accepted engine.OutputAcceptedData
	sink := func(kind string, data any) {
		mu.Lock()
		kinds = append(kinds, kind)
		if value, ok := data.(engine.OutputAcceptedData); ok {
			accepted = value
		}
		mu.Unlock()
	}
	e.engine = engine.New(e.fake, e.runner, llm.DefaultDoer(), engine.Config{
		AgentDir: e.agentDir,
		Models:   endmintest.TestPrefs(),
		Events:   sink,
	})
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"advance"}`)
	must(t, err)
	if !res.IsError {
		t.Fatalf("invalid handoff = %+v", res)
	}
	doc := handoffMarkdown(t, workflow.StageResearch, "# Findings")
	e.handoff("# Findings", "advance")
	e.nextAuto()
	mu.Lock()
	got := append([]string(nil), kinds...)
	data := accepted
	mu.Unlock()
	want := []string{
		engine.EventTransition,
		engine.EventTransition,
		engine.EventOutputRejected,
		engine.EventOutputAccepted,
		engine.EventTransition,
		engine.EventKnowledgeIndexed,
		engine.EventTransition,
		engine.EventVerdict,
	}
	if !equalStrings(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if data.Markdown != strings.TrimSpace(doc) {
		t.Fatalf("accepted markdown = %q, want the submitted handoff %q", data.Markdown, strings.TrimSpace(doc))
	}
	if data.Path != e.store.ArtifactPath(id, workflow.StageResearch) {
		t.Fatalf("accepted path = %q", data.Path)
	}
}

func TestTransitionEvents(t *testing.T) {
	t.Run("advance opens the next stage", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
		base := len(transitionEvents(t, e))
		if res := e.handoff("# Findings", "advance"); res.IsError {
			t.Fatalf("handoff = %+v", res)
		}
		e.nextAuto()
		e.beginStage()
		if got := e.marker().Stage; got != workflow.StageDesign {
			t.Fatalf("stage after advance = %d, want Design", got)
		}
		opened := transitionEvents(t, e)[base:]
		if len(opened) == 0 {
			t.Fatal("an accepted handoff must open a transition")
		}
		for _, value := range opened {
			if !value.Active || value.Label != workflow.Stages[workflow.StageDesign].Label {
				t.Fatalf("transition = %+v, want an active handover to Design", value)
			}
		}
	})

	t.Run("pause closes the transition", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		must(t, e.engine.RunCommand(e.ctx, "workflow-pause", ""))
		e.advanceWithReceipt("advance")
		base := len(transitionEvents(t, e))
		e.nextAuto()
		if value := lastTransition(t, e); value.Active {
			t.Fatalf("transition after a paused advance = %+v, want it closed", value)
		}
		if got := transitionEvents(t, e)[base:]; len(got) < 2 || !got[0].Active {
			t.Fatalf("transitions = %+v, want the handover to open then close", got)
		}
		if st := e.readState(id); !st.Paused || st.Stage != workflow.StageResearch {
			t.Fatalf("state while paused = %+v", st)
		}
	})

	t.Run("finish closes the transition", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
		e.handoff("# Findings", "done")
		e.nextAuto()
		if value := lastTransition(t, e); value.Active {
			t.Fatalf("transition after finish = %+v, want it closed", value)
		}
		if st := e.readState(id); !st.Completed {
			t.Fatalf("state after finish = %+v", st)
		}
	})

	t.Run("escalate closes the transition", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
		_, err := e.store.UpdateState(id, func(st *workflow.State) { st.Recoveries = workflow.MaxRecoveries })
		must(t, err)
		base := len(transitionEvents(t, e))
		e.handoff("# Blocked out", "blocked")
		e.nextAuto()
		if value := lastTransition(t, e); value.Active {
			t.Fatalf("transition after escalation = %+v, want it closed", value)
		}
		if got := transitionEvents(t, e)[base:]; len(got) < 2 || !got[0].Active {
			t.Fatalf("transitions = %+v, want the handover to open then close", got)
		}
		if st := e.readState(id); !st.Escalated {
			t.Fatalf("state after escalation = %+v", st)
		}
	})

	t.Run("abort closes the transition", func(t *testing.T) {
		e := newEnv(t)
		res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: startPrompt, Source: "interactive"})
		if res.Action != engine.InputHandled || res.SendAfter == nil {
			t.Fatalf("OnInput = %+v, want a queued workflow", res)
		}
		if value := lastTransition(t, e); !value.Active {
			t.Fatalf("transition while queued = %+v, want it open", value)
		}
		e.settleAborted()
		if value := lastTransition(t, e); value.Active {
			t.Fatalf("transition after an aborted settle = %+v, want it closed", value)
		}
		if len(e.messages()) != 0 {
			t.Fatalf("an aborted settle must not dispatch the queued workflow: %+v", e.messages())
		}
	})

	t.Run("error path closes the transition", func(t *testing.T) {
		e := newEnv(t)
		e.startResearch(startPrompt)
		must(t, e.engine.RunCommand(e.ctx, "workflow-next", ""))
		if value := lastTransition(t, e); value.Active {
			t.Fatalf("transition after a refused advance = %+v, want it closed", value)
		}
		e.expectNotify("warning", fmt.Sprintf(engine.NotifyCannotAdvanceFmt, workflow.ErrNoSavedHandoff))
	})

	t.Run("finalizeMissingHandoff escalation closes the transition", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		for range 3 {
			e.settle()
		}
		e.nextAuto()
		e.beginStage()
		for range 2 {
			e.settle()
			e.expectMessage(e.repairMessage(), false)
		}
		base := len(transitionEvents(t, e))
		e.settle()
		if value := lastTransition(t, e); value.Active {
			t.Fatalf("transition after the exhausted repair budget = %+v, want it closed", value)
		}
		if got := transitionEvents(t, e)[base:]; len(got) < 2 || !got[0].Active {
			t.Fatalf("transitions = %+v, want the handover to open then close", got)
		}
		if st := e.readState(id); !st.Escalated {
			t.Fatalf("state after the exhausted repair budget = %+v, want the halt", st)
		}
	})
}

func transitionEvents(t *testing.T, e *env) []engine.TransitionData {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []engine.TransitionData
	for _, event := range e.events {
		if event.Kind != engine.EventTransition {
			continue
		}
		data, ok := event.Data.(engine.TransitionData)
		if !ok {
			t.Fatalf("transition data = %T", event.Data)
		}
		out = append(out, data)
	}
	return out
}

func lastTransition(t *testing.T, e *env) engine.TransitionData {
	t.Helper()
	all := transitionEvents(t, e)
	if len(all) == 0 {
		t.Fatal("no transition event")
	}
	return all[len(all)-1]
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
	if !strings.Contains(accepted.Markdown, engine.SyntheticBlockedBody) {
		t.Fatalf("accepted markdown = %q, want the synthetic body", accepted.Markdown)
	}
	if body := e.readFile(path); accepted.Markdown != strings.TrimSpace(body) {
		t.Fatalf("accepted markdown = %q, want the saved handoff %q", accepted.Markdown, strings.TrimSpace(body))
	}
}

func lastOutputAccepted(t *testing.T, e *env) engine.OutputAcceptedData {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, v := range slices.Backward(e.events) {
		if v.Kind != engine.EventOutputAccepted {
			continue
		}
		data, ok := v.Data.(engine.OutputAcceptedData)
		if !ok {
			t.Fatalf("output_accepted data = %T", v.Data)
		}
		return data
	}
	t.Fatal("no output_accepted event")
	return engine.OutputAcceptedData{}
}

func handoffOutcome(t *testing.T, desc engine.Description) schema {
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

func handoffEnum(t *testing.T, desc engine.Description) []string {
	t.Helper()
	return handoffOutcome(t, desc).Enum
}

func equalStrings(a, b []string) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}
