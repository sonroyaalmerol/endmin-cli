package coding_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestGuardrails_WorkflowStart(t *testing.T) {
	e := newEnv(t)
	_, err := e.execute("workflow_start", `{"task":"   "}`)
	expectError(t, err, "The workflow requires a nonempty task.")
	_, err = e.execute("workflow_start", `{"task":"Fix it","stage":"design"}`)
	expectError(t, err, "Starting at Design needs context: the findings and decisions it relies on.")
	if len(e.messages()) != 0 {
		t.Fatalf("rejected starts must send nothing: %+v", e.messages())
	}

	res, err := e.execute("workflow_start", fmt.Sprintf(`{"task":%q}`, startPrompt))
	must(t, err)
	if res.Text != "Opening a fresh Research session when this turn settles." || !res.Terminate || res.IsError {
		t.Fatalf("workflow_start = %+v", res)
	}
	_, err = e.execute("workflow_start", `{"task":"Another"}`)
	expectError(t, err, "A workflow is already queued.")
	if len(e.messages()) != 0 {
		t.Fatalf("the workflow must wait for the turn to settle: %+v", e.messages())
	}

	researchSession := e.fake.SessionID()
	e.settle()
	e.expectMessage("/workflow", true)
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	id := e.runID()
	root := e.store.RunDir(id)
	if got := e.readFile(filepath.Join(root, "task.md")); got != startPrompt+"\n" {
		t.Fatalf("task.md = %q", got)
	}
	if got := e.readFile(filepath.Join(root, "cwd.txt")); got != e.project {
		t.Fatalf("cwd.txt = %q", got)
	}
	if _, err := e.store.Stat(filepath.Join(root, "prior.md")); !os.IsNotExist(err) {
		t.Fatalf("no prior.md expected for a first run: %v", err)
	}
	st := e.readState(id)
	if st.SessionID != e.fake.SessionID() || st.SessionID == researchSession || st.Stage != 0 || st.Paused || st.Recoveries != 0 || st.Completed {
		t.Fatalf("state after start = %+v", st)
	}
	marker := e.marker()
	if marker.ID != id || marker.Stage != 0 || marker.Primary == nil || *marker.Primary != (spec.Current{Provider: "zai", ID: "glm-5.4"}) {
		t.Fatalf("marker = %+v, want Research for %s with the zai/glm-5.4 primary", marker, id)
	}
	if got := e.lastMarkerEntry(); got != fmt.Sprintf(`{"id":%q,"stage":0,"primary":{"provider":"zai","id":"glm-5.4"}}`, id) {
		t.Fatalf("stage marker entry = %s", got)
	}
	if entries := e.fake.CustomEntries(workflow.MarkerType); len(entries) != 1 {
		t.Fatalf("stage marker entries = %s", entries)
	}
	e.expectMessage("/workflow-begin --inherit", true)

	e.beginStage()
	e.expectStatus("Endmin " + id + ": Research")
	e.expectActive("read", "discover_worker", "workflow_handoff", "workflow_control")
	kickoff := fmt.Sprintf("Endmin Research (%s). What the stage starts from is below, whole: %s. Work from it, and do not read it again with a tool. %s", id, workflow.KickoffFirstFmt, fmt.Sprintf(workflow.KickoffStoreFmt, e.store.Workspace())+" "+fmt.Sprintf(workflow.KickoffOutcomesFmt, "advance, fast, done, blocked")+" "+workflow.KickoffTail)
	if got := kickoffText(e.lastMessage().Text); got != kickoff+" "+strings.Join(testkit.TestPrefs().PresetFor("zai", "glm-5.4").KickoffExtra, " ") {
		t.Fatalf("kickoff = %q", got)
	}
	if !strings.Contains(e.lastMessage().Text, "<task path=") {
		t.Fatalf("the task is not in the kickoff: %q", e.lastMessage().Text)
	}
	started := e.fake.CustomEntries(workflow.StageStartedType)
	if len(started) != 1 || string(started[0]) != fmt.Sprintf(`{"id":%q,"stage":0}`, id) {
		t.Fatalf("workflow-stage-started entries = %s", started)
	}
	before := len(e.messages())
	must(t, e.engine.RunCommand(e.ctx, "workflow-begin", "--inherit"))
	if len(e.messages()) != before {
		t.Fatalf("a started stage must not be kicked off twice: %+v", e.messages()[before:])
	}
}

func TestGuardrails_WorkflowStartEntryStageAndUsage(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCurrentModel(&spec.Current{Provider: "anthropic", ID: "claude"})
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	e.expectNotify("warning", "Usage: /workflow <task>")
	if len(e.runIDs()) != 0 {
		t.Fatalf("usage errors must not create runs: %v", e.runIDs())
	}

	res, err := e.execute("workflow_start", `{"task":"Fix it","stage":"design","context":"  Findings from audit  "}`)
	must(t, err)
	if res.Text != "Opening a fresh Design session when this turn settles." || !res.Terminate {
		t.Fatalf("workflow_start = %+v", res)
	}
	e.settle()
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	id := e.runID()
	if got := e.readFile(e.store.ArtifactPath(id, 0)); got != "Findings from audit\n" {
		t.Fatalf("seed artifact = %q", got)
	}
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "task.md")); got != "Fix it\n" {
		t.Fatalf("task.md = %q", got)
	}
	if marker := e.marker(); marker.Stage != workflow.StageDesign {
		t.Fatalf("marker = %+v, want Design", marker)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Design")
	e.expectActive("read", "workflow_handoff", "workflow_control")
	last := e.lastMessage()
	kickoff := fmt.Sprintf("Endmin Design (%s). What the stage starts from is below, whole: %s. Work from it, and do not read it again with a tool. %s", id, workflow.KickoffPriorHandoffFmt, fmt.Sprintf(workflow.KickoffStoreFmt, e.store.Workspace())+" "+fmt.Sprintf(workflow.KickoffOutcomesFmt, "advance, blocked")+" "+workflow.KickoffTail)
	if kickoffText(last.Text) != kickoff || !strings.Contains(last.Text, fmt.Sprintf("<handoff-research path=\"%s\">", e.store.ArtifactPath(id, 0))) {
		t.Fatalf("kickoff = %q\nwant %q", last.Text, kickoff)
	}

	must(t, e.engine.RunCommand(e.ctx, "workflow", "start another"))
	e.expectNotify("warning", "This stage is still running. Message it to steer it, or start the new task after it finishes.")
	if runs := e.runIDs(); len(runs) != 1 {
		t.Fatalf("runs = %v, want only %s", runs, id)
	}
}

func TestGuardrails_WorkflowManualCommand(t *testing.T) {
	e := newEnv(t)
	e.engine.OnSessionStart(e.ctx)
	must(t, e.engine.RunCommand(e.ctx, "workflow", "  Manual task  "))
	id := e.runID()
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "task.md")); got != "Manual task\n" {
		t.Fatalf("task.md = %q", got)
	}
	if _, err := e.store.Stat(filepath.Join(e.store.RunDir(id), workflow.Stages[0].Folder, "output", workflow.Stages[0].Artifact)); !os.IsNotExist(err) {
		t.Fatalf("a Research entry must not seed an artifact: %v", err)
	}
	e.expectMessage("/workflow-begin --inherit", true)
}

func TestGuardrails_WorkflowHandoffAdvance(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	researchSession := e.fake.SessionID()
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	e.expectNotify("warning", "Cannot advance the workflow: This stage has not saved a handoff yet")

	res := e.handoff("# Findings", "advance")
	want := fmt.Sprintf(`Handoff saved: %s. Stop now; endmin applies outcome "advance" automatically when this turn settles.`, e.store.ArtifactPath(id, 0))
	if res.Text != want || !res.Terminate || res.IsError {
		t.Fatalf("handoff = %+v, want %q", res, want)
	}
	if got := e.readFile(e.store.ArtifactPath(id, 0)); got != handoffMarkdown(t, workflow.StageResearch, "# Findings")+"\n" {
		t.Fatalf("research.md = %q", got)
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeAdvance {
		t.Fatalf("outcome = %q, want advance", st.Outcome)
	}

	e.nextAuto()
	design := e.readState(id)
	if design.SessionID != e.fake.SessionID() || design.SessionID == researchSession || design.Stage != workflow.StageDesign || design.Outcome != "" || design.Recoveries != 0 {
		t.Fatalf("state after advance = %+v", design)
	}
	release, err := e.store.AcquireAdvanceLock(id)
	if err != nil {
		t.Fatalf("advance.lock must be released: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Design")
	e.expectActive("read", "workflow_handoff", "workflow_control")

	_, err = e.execute("workflow_handoff", `{"markdown":"# Design","outcome":"done"}`)
	expectError(t, err, workflow.ErrMidStageCannotEnd)
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StagePlan {
		t.Fatalf("marker = %+v, want Plan", marker)
	}
	e.expectStatus("Endmin " + id + ": Plan")
	e.expectActive("read", "workflow_handoff", "workflow_control")
	_, err = e.execute("workflow_handoff", `{"markdown":"# Plan","outcome":"done"}`)
	expectError(t, err, workflow.ErrMidStageCannotEnd)

	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageExecute {
		t.Fatalf("marker = %+v, want Execute", marker)
	}
	e.expectStatus("Endmin " + id + ": Execute")
	e.expectActive("read", "bash", "edit", "write", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker")
	must(t, os.WriteFile(filepath.Join(e.project, "changed.go"), []byte("package retry\n"), 0o600))
	_, err = e.execute("workflow_handoff", `{"markdown":"# Executed","outcome":"done"}`)
	expectError(t, err, workflow.ErrExecuteNeedsImplement)
	e.handoff("# Blocked on purpose", "blocked")
	if st := e.readState(id); st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("a blocked handoff needs no implement receipt: %+v", st)
	}
}

func TestGuardrails_WorkflowHandoffFinishAndFollowUp(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
	res := e.handoff("# Executed", "done")
	if !res.Terminate || res.IsError {
		t.Fatalf("handoff = %+v", res)
	}
	session := e.fake.SessionID()
	e.nextAuto()
	st := e.readState(id)
	if !st.Completed || st.Escalated || st.Cancelled {
		t.Fatalf("state after finish = %+v", st)
	}
	if e.fake.SessionID() != session {
		t.Fatalf("finishing must stay in the stage session")
	}
	e.expectStatus("Endmin " + id + ": complete")
	e.expectNotify("info", "Workflow complete: "+e.store.ArtifactPath(id, 3))
	_, err := e.execute("workflow_control", `{"action":"pause"}`)
	expectError(t, err, "No active workflow stage here. For new work use workflow_start.")
	e.expectActive("read", "bash", "edit", "write", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker")

	e.fake.SetIdle(true)
	must(t, e.engine.RunCommand(e.ctx, "workflow", "Fix the remaining flaky test"))
	runs := e.runIDs()
	if len(runs) != 2 {
		t.Fatalf("runs = %v", runs)
	}
	next := runs[0]
	if next == id {
		next = runs[1]
	}
	root := e.store.RunDir(next)
	if got := e.readFile(filepath.Join(root, "task.md")); got != "Fix the remaining flaky test\n" {
		t.Fatalf("task.md = %q", got)
	}
	if _, err := e.store.Stat(filepath.Join(root, "prior.md")); !os.IsNotExist(err) {
		t.Fatalf("a follow-up run must not copy a prior handoff into the run: %v", err)
	}
	if marker := e.marker(); marker.ID != next || marker.Stage != workflow.StageResearch {
		t.Fatalf("marker = %+v, want a Research follow-up for %s", marker, next)
	}
	e.beginStage()
	e.expectStatus("Endmin " + next + ": Research")
	e.expectActive("read", "discover_worker", "workflow_handoff", "workflow_control")
	kickoff := e.lastMessage().Text
	if !strings.Contains(kickoff, fmt.Sprintf("Endmin Research (%s). ", next)) || strings.Contains(kickoff, "previous handoff") || strings.Contains(kickoff, "continues an earlier run") {
		t.Fatalf("follow-up kickoff = %q", kickoff)
	}
}

func TestGuardrails_FollowUpAfterCompletedRunStartsNewWorkflow(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
	e.handoff("# Executed", "done")
	e.nextAuto()
	e.fake.SetIdle(true)

	prompt := "Refactor the scheduler to inject a clock and add deterministic tests."
	expectInput(t, e.engine.OnInput(e.ctx, adapter.InputEvent{Text: prompt, Source: "interactive"}), adapter.InputResult{Action: adapter.InputHandled, SendAfter: &spec.SendSpec{Text: "/workflow", Opts: spec.SendOpts{ExpandTemplates: true}}})
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	runs := e.runIDs()
	if len(runs) != 2 {
		t.Fatalf("runs = %v, want a follow-up run", runs)
	}
	next := runs[0]
	if next == id {
		next = runs[1]
	}
	root := e.store.RunDir(next)
	if got := e.readFile(filepath.Join(root, "task.md")); got != prompt+"\n" {
		t.Fatalf("task.md = %q", got)
	}
	if _, err := e.store.Stat(filepath.Join(root, "prior.md")); !os.IsNotExist(err) {
		t.Fatalf("a follow-up run must not copy a prior handoff into the run: %v", err)
	}

	stopped := newEnv(t)
	stoppedID := stopped.startResearch(startPrompt)
	_, err := stopped.execute("workflow_control", `{"action":"stop"}`)
	must(t, err)
	if st := stopped.readState(stoppedID); !st.Completed || !st.Cancelled {
		t.Fatalf("state after stop = %+v", st)
	}
	if res := stopped.engine.OnInput(stopped.ctx, adapter.InputEvent{Text: prompt, Source: "interactive"}); res != (adapter.InputResult{}) {
		t.Fatalf("a stopped run must not route a follow-up: %+v", res)
	}
	if runs := stopped.runIDs(); len(runs) != 1 {
		t.Fatalf("runs after stop = %v, want only %s", runs, stoppedID)
	}
}

func TestGuardrails_FollowUpAfterFinishedResearch(t *testing.T) {
	researched := func(t *testing.T) (*env, string) {
		t.Helper()
		e := newEnv(t)
		id := e.startResearch("Give me your opinions on this project and how to improve it.")
		e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
		e.handoff("Split the scheduler and inject a clock.", "done")
		e.nextAuto()
		if st := e.readState(id); !st.Completed || st.Stage != workflow.StageResearch {
			t.Fatalf("state after Research done = %+v", st)
		}
		e.fake.SetIdle(true)
		return e, id
	}
	newRun := func(t *testing.T, e *env, id string) string {
		t.Helper()
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		runs := e.runIDs()
		if len(runs) != 2 {
			t.Fatalf("runs = %v, want a follow-up run", runs)
		}
		if runs[0] == id {
			return runs[1]
		}
		return runs[0]
	}

	for _, text := range []string{
		"all of that feels good. let's go ahead and resolve all that and actually implement all that.",
		"go ahead",
		"implement the recommendations",
	} {
		t.Run(text, func(t *testing.T) {
			e, id := researched(t)
			findings := e.readFile(e.store.ArtifactPath(id, workflow.StageResearch))
			expectInput(t, e.engine.OnInput(e.ctx, adapter.InputEvent{Text: text, Source: "interactive"}), adapter.InputResult{Action: adapter.InputHandled, SendAfter: &spec.SendSpec{Text: "/workflow", Opts: spec.SendOpts{ExpandTemplates: true}}})
			e.expectNotify("info", fmt.Sprintf(workflow.NotifyContinueRunFmt, id))
			next := newRun(t, e, id)
			if marker := e.marker(); marker.ID != next || marker.Stage != workflow.StageDesign {
				t.Fatalf("marker = %+v, want Design for %s", marker, next)
			}
			if got := e.readFile(e.store.ArtifactPath(next, workflow.StageResearch)); got != findings {
				t.Fatalf("Design must start from the finished Research handoff, got %q", got)
			}
			task := e.readFile(filepath.Join(e.store.RunDir(next), "task.md"))
			if !strings.HasPrefix(task, text) || !strings.Contains(task, id) || !strings.Contains(task, "Give me your opinions") {
				t.Fatalf("task.md = %q", task)
			}
			e.beginStage()
			if kickoff := e.lastMessage().Text; !strings.Contains(kickoff, "Split the scheduler and inject a clock.") {
				t.Fatalf("Design kickoff lacks the findings: %q", kickoff)
			}
		})
	}

	t.Run("unrelated task researches afresh", func(t *testing.T) {
		e, id := researched(t)
		expectInput(t, e.engine.OnInput(e.ctx, adapter.InputEvent{Text: startPrompt, Source: "interactive"}), adapter.InputResult{Action: adapter.InputHandled, SendAfter: &spec.SendSpec{Text: "/workflow", Opts: spec.SendOpts{ExpandTemplates: true}}})
		next := newRun(t, e, id)
		if marker := e.marker(); marker.ID != next || marker.Stage != workflow.StageResearch {
			t.Fatalf("marker = %+v, want Research for %s", marker, next)
		}
		if _, err := e.store.Stat(filepath.Join(e.store.RunDir(next), workflow.EarlierRunNote)); !os.IsNotExist(err) {
			t.Fatalf("an unrelated task must not carry the earlier run: %v", err)
		}
	})

	t.Run("acknowledgement passes through", func(t *testing.T) {
		e, _ := researched(t)
		for _, text := range []string{"thanks", "ok", "why the scheduler first?"} {
			if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: text, Source: "interactive"}); res != (adapter.InputResult{}) {
				t.Fatalf("%q must pass through: %+v", text, res)
			}
		}
		if runs := e.runIDs(); len(runs) != 1 {
			t.Fatalf("runs = %v, want no new run", runs)
		}
	})
}

func TestGuardrails_ShortFollowUpRouting(t *testing.T) {
	finished := func(t *testing.T) (*env, string) {
		t.Helper()
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.advanceTo(workflow.StageExecute)
		e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
		e.handoff("# Executed", "done")
		e.nextAuto()
		if st := e.readState(id); !st.Completed || st.Cancelled || st.Escalated {
			t.Fatalf("state after finish = %+v", st)
		}
		e.fake.SetIdle(true)
		return e, id
	}

	t.Run("short follow-up starts a run", func(t *testing.T) {
		e, id := finished(t)
		prompt := "resolve all risks"
		expectInput(t, e.engine.OnInput(e.ctx, adapter.InputEvent{Text: prompt, Source: "interactive"}), adapter.InputResult{Action: adapter.InputHandled, SendAfter: &spec.SendSpec{Text: "/workflow", Opts: spec.SendOpts{ExpandTemplates: true}}})
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		runs := e.runIDs()
		if len(runs) != 2 {
			t.Fatalf("runs = %v, want a follow-up run", runs)
		}
		next := runs[0]
		if next == id {
			next = runs[1]
		}
		root := e.store.RunDir(next)
		if got := e.readFile(filepath.Join(root, "task.md")); got != prompt+"\n" {
			t.Fatalf("task.md = %q", got)
		}
		executed := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
		if got := e.readFile(filepath.Join(root, workflow.EarlierRunNote)); got != executed {
			t.Fatalf("%s = %q, want the finished run's last handoff", workflow.EarlierRunNote, got)
		}
		e.beginStage()
		if kickoff := e.lastMessage().Text; !strings.Contains(kickoff, workflow.KickoffEarlierRunFmt) || !strings.Contains(kickoff, "<earlier-run path=") {
			t.Fatalf("Research kickoff lacks the earlier run: %q", kickoff)
		}
	})

	t.Run("go-ahead after Execute passes through", func(t *testing.T) {
		e, _ := finished(t)
		if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "go ahead", Source: "interactive"}); res != (adapter.InputResult{}) {
			t.Fatalf("nothing is left to go ahead with: %+v", res)
		}
	})

	t.Run("approval passes through", func(t *testing.T) {
		e, _ := finished(t)
		if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "go ahead and push", Source: "interactive"}); res != (adapter.InputResult{}) {
			t.Fatalf("an approval must pass through: %+v", res)
		}
		if runs := e.runIDs(); len(runs) != 1 {
			t.Fatalf("runs = %v, want no new run", runs)
		}
	})

	t.Run("stopped run passes through", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		_, err := e.execute("workflow_control", `{"action":"stop"}`)
		must(t, err)
		if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "resolve all risks", Source: "interactive"}); res != (adapter.InputResult{}) {
			t.Fatalf("a stopped run must pass a follow-up through: %+v", res)
		}
		if runs := e.runIDs(); len(runs) != 1 {
			t.Fatalf("runs = %v, want only %s", runs, id)
		}
	})

	t.Run("fresh session passes through", func(t *testing.T) {
		e := newEnv(t)
		e.engine.OnSessionStart(e.ctx)
		if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "resolve all risks", Source: "interactive"}); res != (adapter.InputResult{}) {
			t.Fatalf("without a finished run a short follow-up must pass through: %+v", res)
		}
		if runs := e.runIDs(); len(runs) != 0 {
			t.Fatalf("runs = %v, want none", runs)
		}
	})

	t.Run("escalated run passes through", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		_, err := e.store.UpdateState(id, func(st *workflow.State) { st.Escalated = true })
		must(t, err)
		e.fake.SetSessionID("session-escalated-elsewhere")
		e.fake.SetIdle(true)
		if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "resolve all risks", Source: "interactive"}); res != (adapter.InputResult{}) {
			t.Fatalf("an escalated run must pass a follow-up through: %+v", res)
		}
		if runs := e.runIDs(); len(runs) != 1 {
			t.Fatalf("runs = %v, want only %s", runs, id)
		}
	})
}

func TestGuardrails_NonStartIntents(t *testing.T) {
	prompts := []string{
		"push it",
		"commit and push the changes",
		"pause the workflow",
		"redo the plan",
	}
	fresh := func(t *testing.T, prompt string) {
		e := newEnv(t)
		e.engine.OnSessionStart(e.ctx)
		if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: prompt, Source: "interactive"}); res != (adapter.InputResult{}) {
			t.Fatalf("%q must pass through: %+v", prompt, res)
		}
		if runs := e.runIDs(); len(runs) != 0 {
			t.Fatalf("%q runs = %v, want none", prompt, runs)
		}
		if len(e.fake.Notifies) != 0 {
			t.Fatalf("%q notifies = %+v", prompt, e.fake.Notifies)
		}
	}
	for _, prompt := range prompts {
		t.Run(prompt, func(t *testing.T) { fresh(t, prompt) })
	}

	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	e.receipt(id, "implement", e.store.ArtifactPath(id, workflow.StageExecute))
	e.handoff("# Executed", "done")
	e.nextAuto()
	e.fake.SetIdle(true)
	for _, prompt := range prompts {
		if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: prompt, Source: "interactive"}); res != (adapter.InputResult{}) {
			t.Fatalf("%q after a done run must pass through: %+v", prompt, res)
		}
	}
	if runs := e.runIDs(); len(runs) != 1 {
		t.Fatalf("runs = %v, want only %s", runs, id)
	}
}

func TestGuardrails_AdhocEditBudget(t *testing.T) {
	finished := func(t *testing.T) (*env, string) {
		t.Helper()
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.advanceTo(workflow.StageExecute)
		e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
		e.handoff("# Executed", "done")
		e.nextAuto()
		if st := e.readState(id); !st.Completed || st.Cancelled || st.Escalated {
			t.Fatalf("state after finish = %+v", st)
		}
		return e, id
	}
	call := func(e *env, tool, path string) *workflow.Block {
		t.Helper()
		blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: tool, Input: map[string]any{"path": path}})
		if mutated != nil {
			t.Fatalf("%s %s mutated input = %v", tool, path, mutated)
		}
		return blk
	}
	expectPass := func(e *env, tool, path string) {
		t.Helper()
		if blk := call(e, tool, path); blk != nil {
			t.Fatalf("%s %s = %+v, want pass", tool, path, blk)
		}
	}
	expectBlocked := func(e *env, tool, path string) {
		t.Helper()
		if blk := call(e, tool, path); blk == nil || !blk.Block || blk.Reason != workflow.ErrAdhocBudget {
			t.Fatalf("%s %s = %+v, want the ad-hoc budget block", tool, path, blk)
		}
	}

	t.Run("fourth distinct file is blocked", func(t *testing.T) {
		e, _ := finished(t)
		expectPass(e, "edit", "a.go")
		expectPass(e, "edit", "b.go")
		expectPass(e, "edit", "a.go")
		expectPass(e, "write", "c.go")
		expectBlocked(e, "edit", "d.go")
		expectBlocked(e, "write", "d.go")
		expectPass(e, "edit", "c.go")
	})

	t.Run("interactive input resets the budget", func(t *testing.T) {
		e, _ := finished(t)
		for _, path := range []string{"a.go", "b.go", "c.go"} {
			expectPass(e, "edit", path)
		}
		expectBlocked(e, "edit", "d.go")
		e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "thanks", Source: coding.SourceInteractive})
		expectPass(e, "edit", "d.go")
	})

	t.Run("extension input keeps the budget", func(t *testing.T) {
		e, _ := finished(t)
		for _, path := range []string{"a.go", "b.go", "c.go"} {
			expectPass(e, "edit", path)
		}
		e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "thanks", Source: coding.SourceExtension})
		expectBlocked(e, "edit", "d.go")
	})

	t.Run("bash is never blocked", func(t *testing.T) {
		e, _ := finished(t)
		for range 5 {
			blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "bash", Input: map[string]any{"command": "ls"}})
			if blk != nil || mutated != nil {
				t.Fatalf("bash = %+v %v, want pass", blk, mutated)
			}
		}
	})

	t.Run("fresh session is not capped", func(t *testing.T) {
		e := newEnv(t)
		for _, path := range []string{"a.go", "b.go", "c.go", "d.go", "e.go"} {
			expectPass(e, "edit", path)
		}
	})

	t.Run("stopped run is not capped", func(t *testing.T) {
		e := newEnv(t)
		e.startResearch(startPrompt)
		_, err := e.execute("workflow_control", `{"action":"stop"}`)
		must(t, err)
		for _, path := range []string{"a.go", "b.go", "c.go", "d.go", "e.go"} {
			expectPass(e, "edit", path)
		}
	})

	t.Run("escalated run is not capped", func(t *testing.T) {
		e, id := finished(t)
		st := e.readState(id)
		st.Escalated = true
		must(t, e.store.SaveState(id, st))
		for _, path := range []string{"a.go", "b.go", "c.go", "d.go", "e.go"} {
			expectPass(e, "edit", path)
		}
	})
}

func TestGuardrails_WorkflowHandoffRecoverAndEscalate(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)

	e.handoff("# Blocked evidence", "blocked")
	session := e.fake.SessionID()
	e.nextAuto()
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "recovery-1.md")); got != handoffMarkdown(t, workflow.StageExecute, "# Blocked evidence")+"\n" {
		t.Fatalf("recovery-1.md = %q", got)
	}
	e.expectNotify("info", "Execute was blocked. Starting recovery pass 1 in Research.")
	st := e.readState(id)
	if st.Stage != workflow.StageResearch || st.Recoveries != 1 || st.SessionID == session || st.Outcome != "" || st.Escalated {
		t.Fatalf("state after recovery = %+v", st)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Research")
	e.expectActive("read", "discover_worker", "workflow_handoff", "workflow_control")

	res, err := e.execute("workflow_control", `{"action":"jump","stage":"execute","brief":"Findings: use approach B"}`)
	must(t, err)
	if res.Text != "Switching to Execute when this turn settles. Stop now." || !res.Terminate {
		t.Fatalf("jump = %+v", res)
	}
	if got := e.readFile(e.store.ArtifactPath(id, 2)); got != "Findings: use approach B\n" {
		t.Fatalf("plan.md seed = %q", got)
	}
	if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageExecute {
		t.Fatalf("jump = %v, want 3", st.Jump)
	}
	e.nextAuto()
	e.expectNotify("info", "Switching to Execute as requested.")
	st = e.readState(id)
	if st.Stage != workflow.StageExecute || st.Recoveries != 1 || st.Jump != nil || st.Paused {
		t.Fatalf("state after jump = %+v", st)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Execute")
	e.expectActive("read", "bash", "edit", "write", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker")

	e.handoff("# Blocked again", "blocked")
	e.nextAuto()
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "recovery-2.md")); got != handoffMarkdown(t, workflow.StageExecute, "# Blocked again")+"\n" {
		t.Fatalf("recovery-2.md = %q", got)
	}
	e.expectNotify("info", "Execute was blocked. Starting recovery pass 2 in Research.")
	st = e.readState(id)
	if st.Stage != workflow.StageResearch || st.Recoveries != 2 {
		t.Fatalf("state after second recovery = %+v", st)
	}
	e.beginStage()

	_, err = e.execute("workflow_control", `{"action":"jump","stage":"execute","brief":"Findings: approach C"}`)
	must(t, err)
	e.nextAuto()
	e.beginStage()
	e.handoff("# Blocked thrice", "blocked")
	e.nextAuto()
	st = e.readState(id)
	if !st.Escalated || st.Completed || st.Stage != workflow.StageExecute || st.Recoveries != 2 {
		t.Fatalf("state after escalation = %+v", st)
	}
	if _, err := e.store.Stat(filepath.Join(e.store.RunDir(id), "recovery-3.md")); !os.IsNotExist(err) {
		t.Fatalf("escalation must not start a recovery pass: %v", err)
	}
	e.expectStatus("Endmin " + id + ": needs operator guidance")
	e.expectNotify("warning", fmt.Sprintf("The workflow is still blocked after 2 recovery passes: %s. Your next message is kept as guidance for every later stage and starts another recovery pass.", e.store.ArtifactPath(id, 3)))

	e.say("Use approach D")
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "overrides.md")); got != "- (Execute) Use approach D\n" {
		t.Fatalf("overrides.md = %q", got)
	}
	e.expectMessage("/workflow-next", true)
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", ""))
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "recovery-3.md")); got != handoffMarkdown(t, workflow.StageExecute, "# Blocked thrice")+"\n" {
		t.Fatalf("recovery-3.md = %q", got)
	}
	e.expectNotify("info", "Execute was blocked. Starting recovery pass 3 in Research.")
	st = e.readState(id)
	if st.Stage != workflow.StageResearch || st.Recoveries != 3 || st.Escalated || st.Paused {
		t.Fatalf("state after operator-approved recovery = %+v", st)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Research")
	if kickoff := e.lastMessage().Text; !strings.Contains(kickoff, workflow.KickoffRecoveryFmt) || !strings.Contains(kickoff, "recovery-3.md") || !strings.Contains(kickoff, workflow.KickoffOverridesFmt) {
		t.Fatalf("recovery kickoff = %q", kickoff)
	}
}

func TestGuardrails_TheNextMessageEndsAPause(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	_, err := e.execute("workflow_control", `{"action":"pause"}`)
	must(t, err)
	e.say("what did you find so far?")
	if st := e.readState(id); !st.Paused {
		t.Fatalf("a message before the stage ends must keep the pause: %+v", st)
	}

	e.advanceWithReceipt("advance")
	session := e.fake.SessionID()
	e.nextAuto()
	if e.fake.SessionID() != session {
		t.Fatalf("an auto advance must hold while paused")
	}
	e.expectStatus("Endmin " + id + ": paused after Research")
	e.expectNotify("info", "The workflow paused after Research. Your next message continues it.")

	e.say("Prefer approach B")
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "overrides.md")); got != "- (Research) Prefer approach B\n" {
		t.Fatalf("overrides.md = %q", got)
	}
	e.expectMessage("/workflow-next --auto", true)
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	st := e.readState(id)
	if st.Paused || st.Stage != workflow.StageDesign {
		t.Fatalf("the message must apply the saved outcome: %+v", st)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Design")
}

func TestGuardrails_AdvanceLockContention(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	release, err := e.store.AcquireAdvanceLock(id)
	must(t, err)
	session := e.fake.SessionID()
	e.advanceWithReceipt("advance")
	e.nextAuto()
	if e.fake.SessionID() != session {
		t.Fatalf("a held advance.lock must block the transition")
	}
	if got := e.lastNotify(); got.Level != "warning" || !strings.HasPrefix(got.Message, "Cannot advance the workflow: ") {
		t.Fatalf("notify = %+v, want a Cannot advance the workflow warning", got)
	}
	if st := e.readState(id); st.Stage != workflow.StageResearch {
		t.Fatalf("state = %+v", st)
	}
	must(t, release())
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageDesign {
		t.Fatalf("marker = %+v, want Design after the lock is released", marker)
	}
}

func TestGuardrails_WorkflowControl(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"research"}`)
	expectError(t, err, workflow.ErrJumpCurrentStage)
	_, err = e.execute("workflow_control", `{"action":"jump","stage":"execute"}`)
	expectError(t, err, workflow.JumpNeedsBriefText(workflow.StageExecute))
	_, err = e.execute("workflow_control", `{"action":"jump"}`)
	expectError(t, err, "Jump needs a target stage.")

	statuses, toolSets := len(e.fake.Statuses), len(e.fake.ActiveToolsLog)
	res, err := e.execute("workflow_control", `{"action":"pause"}`)
	must(t, err)
	if res.Text != "The workflow will pause after Research." || res.Terminate {
		t.Fatalf("pause = %+v", res)
	}
	if st := e.readState(id); !st.Paused {
		t.Fatalf("state after pause = %+v", st)
	}
	res, err = e.execute("workflow_control", `{"action":"resume"}`)
	must(t, err)
	if res.Text != "Resumed; finish this stage normally." || res.Terminate {
		t.Fatalf("resume = %+v", res)
	}
	if st := e.readState(id); st.Paused {
		t.Fatalf("state after resume = %+v", st)
	}
	res, err = e.execute("workflow_control", `{"action":"resume"}`)
	must(t, err)
	if res.Text != "Resumed; finish this stage normally." || res.Terminate {
		t.Fatalf("a second resume = %+v", res)
	}
	if len(e.fake.Statuses) != statuses || len(e.fake.ActiveToolsLog) != toolSets {
		t.Fatalf("the pause and resume actions must not touch the status or tools: %+v %+v", e.fake.Statuses[statuses:], e.fake.ActiveToolsLog[toolSets:])
	}
	if got := e.fake.Statuses[len(e.fake.Statuses)-1].Text; got != "Endmin "+id+": Research" {
		t.Fatalf("status = %q", got)
	}

	e.advanceWithReceipt("advance")
	res, err = e.execute("workflow_control", `{"action":"resume"}`)
	must(t, err)
	if res.Text != "Resuming; endmin continues when this turn settles. Stop now." || !res.Terminate {
		t.Fatalf("resume with outcome = %+v", res)
	}
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageDesign {
		t.Fatalf("marker = %+v, want Design", marker)
	}

	res, err = e.execute("workflow_control", `{"action":"jump","stage":"research","brief":"Redo with focus"}`)
	must(t, err)
	if res.Text != "Switching to Research when this turn settles. Stop now." || !res.Terminate {
		t.Fatalf("jump back = %+v", res)
	}
	if got := e.readFile(filepath.Join(e.store.RunDir(id), workflow.RedoNote(workflow.StageResearch))); got != "- Redo with focus\n" {
		t.Fatalf("redo note = %q", got)
	}
	if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageResearch {
		t.Fatalf("jump = %v, want 0", st.Jump)
	}
	e.nextAuto()
	e.expectNotify("info", "Switching to Research as requested.")
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageResearch {
		t.Fatalf("marker = %+v, want Research", marker)
	}

	res, err = e.execute("workflow_control", `{"action":"stop"}`)
	must(t, err)
	if res.Text != "Workflow stopped. All tools are available again; continue the conversation normally." || res.Terminate || res.IsError {
		t.Fatalf("stop = %+v", res)
	}
	st := e.readState(id)
	if !st.Completed || !st.Cancelled {
		t.Fatalf("state after stop = %+v", st)
	}
	e.expectStatus("Endmin " + id + ": closed; chat freely")
	e.expectActive("read", "bash", "edit", "write", "workflow_start", "discover_worker", "implement_worker")
	_, err = e.execute("workflow_control", `{"action":"pause"}`)
	expectError(t, err, "No active workflow stage here. For new work use workflow_start.")
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "bash", Input: map[string]any{"command": "ls"}})
	if blk != nil || mutated != nil {
		t.Fatalf("gating must stop once the stage is closed: %+v %v", blk, mutated)
	}
	e.engine.OnSessionStart(e.ctx)
	e.expectStatus("Endmin " + id + ": closed; chat freely")
	e.expectActive("read", "bash", "edit", "write", "workflow_start", "discover_worker", "implement_worker")
}

func TestGuardrails_ToolCallGating(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	runDir := e.store.RunDir(id)
	researchFile := e.store.ArtifactPath(id, 0)
	must(t, e.store.WriteFile(researchFile, []byte("findings\n"), 0o600))
	call := func(tool string, input map[string]any) (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: tool, Input: input})
	}
	expectBlock := func(tool string, input map[string]any, reason string) {
		t.Helper()
		blk, mutated := call(tool, input)
		if blk == nil || !blk.Block || !strings.HasPrefix(blk.Reason, reason) || mutated != nil {
			t.Fatalf("%s %v = %+v %v, want block %q", tool, input, blk, mutated, reason)
		}
	}
	expectPass := func(tool string, input map[string]any) {
		t.Helper()
		blk, mutated := call(tool, input)
		if blk != nil || mutated != nil {
			t.Fatalf("%s %v = %+v %v, want pass", tool, input, blk, mutated)
		}
	}

	expectPass("read", map[string]any{"path": "retry.go"})
	expectBlock("read", map[string]any{"path": researchFile}, workflow.ErrNativeVirtual)
	expectBlock("read", map[string]any{"path": "@" + researchFile}, workflow.ErrNativeVirtual)
	expectBlock("read", map[string]any{"path": e.store.ContractPath(0)}, workflow.ErrNativeVirtual)
	expectBlock("read", map[string]any{"path": filepath.Join(e.project, ".git", "config")}, workflow.ErrReadResearchBlocked)
	expectBlock("read", map[string]any{"path": filepath.Join(runDir, "cwd.txt")}, workflow.ErrNativeVirtual)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "notes.md")
	must(t, os.WriteFile(outsideFile, []byte("notes\n"), 0o600))
	expectPass("read", map[string]any{"path": outsideFile})
	expectPass("web_enable", map[string]any{})
	expectPass("web_search", map[string]any{"query": "go 1.26 release notes"})
	expectPass("ollama_web_fetch", map[string]any{"url": "https://example.com"})
	expectPass("grep", map[string]any{"path": outsideDir})
	expectPass("find", map[string]any{"path": outsideDir})
	expectPass("ls", map[string]any{"path": outsideDir})
	expectPass("grep", map[string]any{"path": e.project})
	expectBlock("find", map[string]any{"path": filepath.Dir(e.project)}, workflow.ErrListResearchBlocked)
	expectPass("ls", map[string]any{})
	expectBlock("grep", map[string]any{"path": 5}, workflow.ErrPreExecuteToolBlocked)
	expectBlock("bash", map[string]any{"command": "ls"}, workflow.ErrPreExecuteToolBlocked)
	expectBlock("edit", map[string]any{"path": "retry.go"}, workflow.ErrPreExecuteToolBlocked)
	expectPass("workflow_handoff", map[string]any{"markdown": "x"})
	expectPass("workflow_control", map[string]any{"action": "pause"})

	blk, mutated := call("discover_worker", map[string]any{"prompt": "Check PrepareQueue cleanup", "note": "keep"})
	if blk != nil {
		t.Fatalf("research discovery binding = %+v", blk)
	}
	wantInput := map[string]any{"prompt": "Check PrepareQueue cleanup", "note": "keep", "stage": "discover", "runId": id}
	if !equalJSON(mutated, wantInput) {
		t.Fatalf("bound input = %v, want %v", mutated, wantInput)
	}
	expectBlock("discover_worker", map[string]any{"prompt": "x", "runId": "run-def456"}, workflow.ErrWorkerResearchOnly)
	expectBlock("discover_worker", map[string]any{"prompt": "x", "stage": "review"}, workflow.ErrWorkerResearchOnly)
	expectBlock("implement_worker", map[string]any{"prompt": "x"}, workflow.ErrImplementWorkerStage)

	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()
	expectPass("read", map[string]any{"path": "retry.go"})
	expectPass("read", map[string]any{"path": filepath.Join(e.project, "retry.go")})
	expectBlock("read", map[string]any{"path": researchFile}, workflow.ErrNativeVirtual)
	expectBlock("read", map[string]any{"path": ".git/config"}, workflow.ErrReadStageBlocked)
	expectBlock("read", map[string]any{"path": filepath.Join(runDir, "cwd.txt")}, workflow.ErrNativeVirtual)
	expectBlock("read", map[string]any{"path": filepath.Join(e.agentDir, "auth.json")}, workflow.ErrReadNotExist)
	expectBlock("read", map[string]any{"path": 5}, workflow.ErrPreExecuteToolBlocked)
	// A read without a path is about the project.
	expectPass("read", map[string]any{})
	expectBlock("web_search", map[string]any{"query": "go 1.26 release notes"}, workflow.ErrPreExecuteToolBlocked)
	expectPass("grep", map[string]any{"path": outsideDir})
	expectBlock("grep_search", map[string]any{"path": e.store.Workspace()}, workflow.ErrReadStageBlocked)
	expectBlock("discover_worker", map[string]any{"prompt": "x"}, workflow.ErrWorkerResearchOnly)
	expectBlock("edit", map[string]any{"path": "retry.go"}, workflow.ErrPreExecuteToolBlocked)
	expectBlock("implement_worker", map[string]any{"prompt": "x"}, workflow.ErrImplementWorkerStage)
	expectPass("workflow_handoff", map[string]any{"markdown": "x"})

	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()

	blk, mutated = call("implement_worker", map[string]any{"prompt": "x", "extra": true})
	if blk != nil || !equalJSON(mutated, map[string]any{"prompt": "x", "extra": true, "runId": id}) {
		t.Fatalf("implement_worker binding = %+v %v", blk, mutated)
	}
	expectBlock("edit", map[string]any{"path": filepath.Join(runDir, "04_execute", "output", "execution.md")}, workflow.ErrNativeVirtual)
	expectBlock("write", map[string]any{"path": "@" + researchFile}, workflow.ErrNativeVirtual)
	expectBlock("edit", map[string]any{"path": filepath.Join(e.project, "retry.go")}, workflow.ErrExecuteDirectWrite)
	expectBlock("edit", map[string]any{"path": "../escape.go"}, workflow.ErrExecuteDirectWrite)
	expectBlock("edit", map[string]any{}, workflow.ErrExecuteDirectWrite)
	blk, mutated = call("discover_worker", map[string]any{"prompt": "Where is BindTask defined?", "runId": id, "note": 1})
	if blk != nil || !equalJSON(mutated, map[string]any{"prompt": "Where is BindTask defined?", "note": 1}) {
		t.Fatalf("execute exploration binding = %+v %v", blk, mutated)
	}
	expectBlock("discover_worker", map[string]any{"prompt": "Review", "reviewPaths": []any{"retry.go"}}, workflow.ErrExecuteWorkerReview)
	expectBlock("discover_worker", map[string]any{"prompt": "Audit", "model": "antigravity/gemini-4-carbon-medium"}, workflow.ErrExecuteWorkerReview)
	expectBlock("discover_worker", map[string]any{"prompt": "Audit", "model": "antigravity/"}, workflow.ErrExecuteWorkerReview)
	blk, mutated = call("discover_worker", map[string]any{"prompt": "Audit", "model": "zai/glm-5.3-flash"})
	if blk != nil || !equalJSON(mutated, map[string]any{"prompt": "Audit", "model": "zai/glm-5.3-flash"}) {
		t.Fatalf("execute exploration with a worker model = %+v %v", blk, mutated)
	}
	expectPass("bash", map[string]any{"command": "go test ./..."})
	expectPass("read", map[string]any{"path": "retry.go"})
	expectPass("read", map[string]any{"path": ".git/config"})
}

func TestGuardrails_ResearchActivatesWebAndListTools(t *testing.T) {
	e := newEnv(t)
	all := append(e.fake.All(), coding.ResearchListTools...)
	all = append(all, coding.ResearchWebTools...)
	e.fake.SetAllTools(all)
	e.startResearch(startPrompt)
	want := []string{"read", "discover_worker"}
	want = append(want, coding.ResearchListTools...)
	want = append(want, coding.ResearchWebTools...)
	want = append(want, "workflow_handoff", "workflow_control")
	e.expectActive(want...)
}

func equalJSON(a, b map[string]any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func TestGuardrails_AutoStartViaInput(t *testing.T) {
	e := newEnv(t)
	e.engine.OnSessionStart(e.ctx)
	e.expectActive("read", "bash", "edit", "write", "workflow_start", "discover_worker")
	notStarted := []adapter.InputEvent{
		{Text: startPrompt, Source: "extension"},
		{Text: startPrompt, Source: "interactive", HasImages: true},
		{Text: "/compact", Source: "interactive"},
		{Text: "Fix this one-line typo in scheduler.go.", Source: "interactive"},
		{Text: "How would you refactor the backup scheduler?", Source: "interactive"},
		{Text: strings.Repeat("a", workflow.HandoffBytes+1), Source: "interactive"},
	}
	for _, ev := range notStarted {
		if res := e.engine.OnInput(e.ctx, ev); res.Action != "" || res.SendAfter != nil {
			t.Fatalf("OnInput(%+v) = %+v, want pass-through", ev, res)
		}
	}
	e.fake.SetIdle(false)
	if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: startPrompt, Source: "interactive"}); res.Action != "" {
		t.Fatalf("a busy session must not start the workflow: %+v", res)
	}
	e.fake.SetIdle(true)
	if len(e.fake.Notifies) != 0 {
		t.Fatalf("rejected inputs must not notify: %+v", e.fake.Notifies)
	}

	res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: startPrompt, Source: "interactive"})
	if res.Action != adapter.InputHandled || res.Text != "" || res.SendAfter == nil || *res.SendAfter != (spec.SendSpec{Text: "/workflow", Opts: spec.SendOpts{ExpandTemplates: true}}) {
		t.Fatalf("OnInput = %+v, want handled with a deferred /workflow", res)
	}
	e.expectNotify("info", "Opening a fresh Endmin Research session.")
	if len(e.messages()) != 0 {
		t.Fatalf("the dispatch must be deferred until the handler returns: %+v", e.messages())
	}
	if again := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: startPrompt, Source: "interactive"}); again.Action != "" {
		t.Fatalf("only one workflow may queue: %+v", again)
	}

	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	id := e.runID()
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "task.md")); got != startPrompt+"\n" {
		t.Fatalf("task.md = %q", got)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Research")

	_, _ = e.execute("workflow_control", `{"action":"stop"}`)
	e.engine.OnSessionStart(e.ctx)
	e.expectActive("read", "bash", "edit", "write", "workflow_start", "discover_worker", "implement_worker")
}

func TestGuardrails_AbortedSettleDropsQueuedWorkflow(t *testing.T) {
	e := newEnv(t)
	res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: startPrompt, Source: "interactive"})
	if res.Action != adapter.InputHandled || res.SendAfter == nil {
		t.Fatalf("OnInput = %+v, want handled with a deferred /workflow", res)
	}
	e.expectNotify("info", "Opening a fresh Endmin Research session.")
	if len(e.messages()) != 0 {
		t.Fatalf("the dispatch must be deferred until the handler returns: %+v", e.messages())
	}
	e.settleAborted()
	if len(e.messages()) != 0 {
		t.Fatalf("an aborted settle must not dispatch the queued workflow: %+v", e.messages())
	}
	e.expectNotify("warning", workflow.NotifyTurnInterrupted)
	again := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: startPrompt, Source: "interactive"})
	if again.Action != adapter.InputHandled || again.SendAfter == nil {
		t.Fatalf("OnInput after aborted settle = %+v, want the queue cleared", again)
	}
}

func TestGuardrails_NudgesCapAtTwo(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCurrentModel(&spec.Current{Provider: "fake", ID: "echo"})
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	count := func() int { return len(e.messages()) - base }

	e.fake.SetLastAssistantStop("error")
	e.settle()
	e.fake.SetLastAssistantStop("aborted")
	e.settle()
	e.settleAborted()
	if count() != 0 {
		t.Fatalf("error, aborted and interrupted settles must stay quiet: %+v", e.messages()[base:])
	}
	e.expectNotify("warning", "The model stopped Research with an error. Your next message continues the stage.")
	e.fake.SetLastAssistantStop("stop")
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	if count() != 2 {
		t.Fatalf("repairs = %d", count())
	}
	e.settle()
	e.expectMessage("/workflow-next --auto", true)
	if count() != 3 {
		t.Fatalf("no third repair expected: %+v", e.messages()[base:])
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("state = %+v, want a synthetic blocked handoff", st)
	}

	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	e.handoff("# Findings", "advance")
	e.settleAborted()
	if count() != 3 {
		t.Fatalf("an interrupted settle must not advance: %+v", e.messages()[base:])
	}
	e.expectNotify("warning", "The autonomous workflow stopped because the turn was interrupted. Your next message continues it.")
	e.settle()
	e.expectMessage("/workflow-next --auto", true)
	if count() != 4 {
		t.Fatalf("the next turn must apply the saved outcome, not repair: %+v", e.messages()[base:])
	}

	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	e.beginStage()
	base = len(e.messages())
	e.fake.SetLastAssistantStop("stop")
	e.settle()
	e.settle()
	e.settle()
	if got := len(e.messages()) - base; got != 3 {
		t.Fatalf("a fresh stage session starts with a fresh repair budget: %d messages", got)
	}
	e.expectMessage("/workflow-next --auto", true)
}

func TestGuardrails_WorkflowBeginInherit(t *testing.T) {
	e := newEnv(t)
	must(t, e.engine.RunCommand(e.ctx, "workflow-begin", "--inherit"))
	if len(e.messages()) != 0 {
		t.Fatalf("no marker, no kickoff: %+v", e.messages())
	}
	e.fake.SetCurrentModel(&spec.Current{Provider: "zai", ID: "glm-5.4", Thinking: "high"})
	e.settle()
	must(t, e.engine.RunCommand(e.ctx, "workflow", "Manual task"))
	id := e.runID()
	e.fake.SetCurrentModel(&spec.Current{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"})
	must(t, e.engine.RunCommand(e.ctx, "workflow-begin", "--inherit"))
	if len(e.fake.SetModels) != 1 || e.fake.SetModels[0] != (spec.ModelRef{Provider: "zai", ID: "glm-5.4"}) {
		t.Fatalf("setModel calls = %+v", e.fake.SetModels)
	}
	if !slices.Equal(e.fake.ThinkingLevels, []string{"high"}) {
		t.Fatalf("thinking levels = %q", e.fake.ThinkingLevels)
	}
	if cur := e.fake.Current(); cur == nil || cur.ID != "glm-5.4" || cur.Thinking != "high" {
		t.Fatalf("current model = %+v", cur)
	}
	if got := e.lastMarkerEntry(); got != fmt.Sprintf(`{"id":%q,"stage":0,"primary":{"provider":"zai","id":"glm-5.4","thinking":"high"}}`, id) {
		t.Fatalf("stage marker entry = %s", got)
	}
	if got, want := kickoffText(e.lastMessage().Text), fmt.Sprintf("Endmin Research (%s). What the stage starts from is below, whole: %s. Work from it, and do not read it again with a tool. %s", id, workflow.KickoffFirstFmt, fmt.Sprintf(workflow.KickoffStoreFmt, e.store.Workspace())+" "+fmt.Sprintf(workflow.KickoffOutcomesFmt, "advance, fast, done, blocked")+" "+workflow.KickoffTail+" "+strings.Join(testkit.TestPrefs().PresetFor("zai", "glm-5.4").KickoffExtra, " ")); got != want {
		t.Fatalf("kickoff = %q\nwant %q", got, want)
	}

	must(t, e.engine.RunCommand(e.ctx, "workflow-begin", "--inherit"))
	if len(e.fake.SetModels) != 1 {
		t.Fatalf("a started stage must not inherit again: %+v", e.fake.SetModels)
	}
	e.fake.SetSessionID("session-other")
	must(t, e.engine.RunCommand(e.ctx, "workflow-begin", "--inherit"))
	e.expectNotify("warning", "Could not start stage: This stage session is closed. Resume the current workflow stage instead.")
	e.fake.SetSessionID(id)
}

func TestGuardrails_WorkflowBeginFailures(t *testing.T) {
	t.Run("inherit fails", func(t *testing.T) {
		e := newEnv(t)
		e.settle()
		must(t, e.engine.RunCommand(e.ctx, "workflow", "Manual task"))
		e.fake.FindFn = func(provider, id string) (spec.ModelRef, bool) {
			if provider == "zai" {
				return spec.ModelRef{}, false
			}
			return spec.ModelRef{Provider: provider, ID: id}, true
		}
		e.fake.SetCurrentModel(&spec.Current{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"})
		must(t, e.engine.RunCommand(e.ctx, "workflow-begin", "--inherit"))
		e.expectNotify("warning", "Could not inherit zai/glm-5.4. No prompt was sent. Choose a model with /model; your next message starts the stage.")
		if len(e.fake.Messages) != 1 {
			t.Fatalf("no kickoff may be sent: %+v", e.messages())
		}
	})
	t.Run("no primary model", func(t *testing.T) {
		e := newEnv(t)
		e.fake.SetCurrentModel(nil)
		must(t, e.engine.RunCommand(e.ctx, "workflow", "Manual task"))
		must(t, e.engine.RunCommand(e.ctx, "workflow-begin", "--inherit"))
		e.expectNotify("warning", "No primary model is selected. Choose a model with /model; your next message starts the stage.")
		if len(e.fake.Messages) != 1 || len(e.fake.CustomEntries(workflow.StageStartedType)) != 0 {
			t.Fatalf("no kickoff or started entry without a model: %+v", e.messages())
		}
		if got := e.lastMarkerEntry(); got != fmt.Sprintf(`{"id":%q,"stage":0}`, e.runID()) {
			t.Fatalf("the marker must omit primary without a model: %s", got)
		}

		res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "go", Source: coding.SourceInteractive})
		if res.Action != adapter.InputContinue && res.Action != "" {
			t.Fatalf("without a model the message must stay a message: %+v", res)
		}
		e.fake.SetCurrentModel(&spec.Current{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"})
		res = e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "Prefer approach B", Source: coding.SourceInteractive})
		if res.Action != adapter.InputHandled || res.SendAfter == nil || res.SendAfter.Text != "/workflow-begin" {
			t.Fatalf("with a model the next message must start the stage: %+v", res)
		}
		if got := e.readFile(filepath.Join(e.store.RunDir(e.runID()), "overrides.md")); got != "- (Research) Prefer approach B\n" {
			t.Fatalf("overrides.md = %q", got)
		}
		must(t, e.engine.RunCommand(e.ctx, "workflow-begin", ""))
		if kickoff := e.lastMessage().Text; !strings.Contains(kickoff, workflow.KickoffOverridesFmt) {
			t.Fatalf("the kickoff must carry the message: %q", kickoff)
		}
	})
}

func TestGuardrails_NoManualResumeCommands(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	for _, name := range []string{"workflow-pause", "workflow-continue", "workflow-override"} {
		if err := e.engine.RunCommand(e.ctx, name, "note"); err == nil {
			t.Fatalf("/%s must be gone", name)
		}
	}
	e.say("Prefer approach B")
	if _, err := e.store.Stat(filepath.Join(e.store.RunDir(id), "overrides.md")); !os.IsNotExist(err) {
		t.Fatalf("a message to a running stage is chat, not guidance for later stages: %v", err)
	}
}

func TestGuardrails_CommandsOutsideStage(t *testing.T) {
	e := newEnv(t)
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", ""))
	e.expectNotify("warning", "No workflow stage in this session.")
	e.startResearch(startPrompt)
	e.fake.SetSessionID("session-other")
	_, err := e.execute("workflow_handoff", `{"markdown":"# x","outcome":"advance"}`)
	expectError(t, err, workflow.ErrStageSessionClosed)
}

func TestGuardrails_OnInputClearsAwaiting(t *testing.T) {
	e := newEnvWithModels(t, spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Reviewer: {"antigravity/gemini-4-hydrogen-low"},
		spec.Scout:    {"zai/glm-5.3-flash"},
		spec.Primary:  {"zai/glm-5.3-flash"},
	}})
	e.set(func() { e.failedReview = true })
	e.runner.Reset()
	params := `{"prompt":"Audit the retry logic","model":"gemini-4-hydrogen-low"}`
	exhausted, err := e.execute("discover_worker", params)
	must(t, err)
	if !exhausted.IsError || !strings.HasPrefix(exhausted.Text, "No reviewer model is available right now (antigravity/gemini-4-hydrogen-low: quota exhausted)") {
		t.Fatalf("exhausted = %+v", exhausted)
	}
	if names := e.runner.Names(); slices.Contains(names, forbiddenBinary) {
		t.Fatalf("no automatic resend after a 429: %v", names)
	}
	_, err = e.execute("discover_worker", params)
	expectError(t, err, "Wait for the user before trying this worker again.")

	if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: workflow.EndedWithoutHandoffText(0), Source: "extension"}); res.Action != "" {
		t.Fatalf("extension input = %+v", res)
	}
	_, err = e.execute("discover_worker", params)
	expectError(t, err, "Wait for the user before trying this worker again.")

	if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "thanks, continue", Source: "interactive"}); res.Action != "" {
		t.Fatalf("interactive input = %+v", res)
	}
	after, err := e.execute("discover_worker", params)
	must(t, err)
	if !after.IsError || !strings.HasPrefix(after.Text, "No reviewer model is available right now (antigravity/gemini-4-hydrogen-low: quota exhausted)") {
		t.Fatalf("an interactive message must unlock the worker: %+v", after)
	}
	if calls := e.selectCalls(); len(calls) != 0 {
		t.Fatalf("failover must not open a picker: %d", len(calls))
	}
}

func TestGuardrails_ScoutCallCap(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Map the scheduler"}})
	}
	for i := range workflow.MaxScoutCalls {
		blk, mutated := call()
		if blk != nil || mutated == nil || mutated["stage"] != "discover" || mutated["runId"] != id {
			t.Fatalf("scout call %d = %+v %v", i+1, blk, mutated)
		}
	}
	want := fmt.Sprintf(workflow.ErrScoutCapFmt, workflow.MaxScoutCalls)
	blk, mutated := call()
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("ninth scout call = %+v %v, want block %q", blk, mutated, want)
	}
}

func TestGuardrails_ScoutCallCapAllowsExecute(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	for i := range workflow.MaxScoutCalls + 2 {
		blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Where is BindTask?"}})
		if blk != nil || mutated == nil || mutated["prompt"] != "Where is BindTask?" {
			t.Fatalf("execute scout call %d = %+v %v", i+1, blk, mutated)
		}
		if _, present := mutated["stage"]; present {
			t.Fatalf("execute scout call %d must not bind a stage: %v", i+1, mutated)
		}
	}
}

func TestGuardrails_ScoutCallCapSeparateRuns(t *testing.T) {
	e := newEnv(t)
	first := e.startResearch(startPrompt)
	call := func(runID string) (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Map it"}})
	}
	for i := range workflow.MaxScoutCalls {
		if blk, _ := call(first); blk != nil {
			t.Fatalf("run %s scout call %d = %+v", first, i+1, blk)
		}
	}
	if blk, _ := call(first); blk == nil || !blk.Block {
		t.Fatalf("run %s must hit the cap: %+v", first, blk)
	}

	_, err := e.execute("workflow_control", `{"action":"stop"}`)
	must(t, err)
	res, err := e.execute("workflow_start", fmt.Sprintf(`{"task":%q}`, "Second research run"))
	must(t, err)
	if !res.Terminate {
		t.Fatalf("second workflow_start = %+v", res)
	}
	e.settle()
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	ids := e.runIDs()
	if len(ids) != 2 {
		t.Fatalf("runs = %v, want two", ids)
	}
	second := ""
	for _, id := range ids {
		if id != first {
			second = id
		}
	}
	if second == "" {
		t.Fatalf("runs = %v, want a second run beside %s", ids, first)
	}
	e.beginStage()
	for i := range workflow.MaxScoutCalls {
		blk, mutated := call(second)
		if blk != nil || mutated == nil || mutated["runId"] != second {
			t.Fatalf("run %s scout call %d = %+v %v", second, i+1, blk, mutated)
		}
	}
}

func TestGuardrails_ScoutCallCapPersistsAcrossRuntimeReset(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Map the scheduler"}})
	}
	for i := range workflow.MaxScoutCalls {
		if blk, _ := call(); blk != nil {
			t.Fatalf("scout call %d = %+v", i+1, blk)
		}
	}
	if got := e.readState(id).ScoutCalls; got != workflow.MaxScoutCalls {
		t.Fatalf("persisted scout calls = %d, want %d", got, workflow.MaxScoutCalls)
	}
	e.engine.OnSessionStart(e.ctx)
	want := fmt.Sprintf(workflow.ErrScoutCapFmt, workflow.MaxScoutCalls)
	blk, mutated := call()
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("scout call after runtime reset = %+v %v, want block %q", blk, mutated, want)
	}
}

func TestGuardrails_ScoutCallCapRefundsFailedDispatch(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Map the scheduler"}})
	}
	dispatch := func() (adapter.ToolResult, error) {
		t.Helper()
		return e.engine.Execute(e.ctx, "discover_worker", "call-fail", json.RawMessage(fmt.Sprintf(`{"prompt":"Map the scheduler","stage":"discover","runId":%q}`, id)), nil)
	}
	if blk, _ := call(); blk != nil {
		t.Fatalf("first scout call = %+v", blk)
	}
	e.set(func() { e.llmStatus = 500 })
	res, err := dispatch()
	if err == nil && !res.IsError {
		t.Fatalf("failed dispatch = %+v %v, want an error", res, err)
	}
	if got := e.readState(id).ScoutCalls; got != 0 {
		t.Fatalf("refunded scout calls = %d, want 0", got)
	}
	e.set(func() { e.llmStatus = 0 })
	for i := range workflow.MaxScoutCalls {
		if blk, _ := call(); blk != nil {
			t.Fatalf("scout call %d after a refund = %+v", i+1, blk)
		}
	}
	want := fmt.Sprintf(workflow.ErrScoutCapFmt, workflow.MaxScoutCalls)
	blk, mutated := call()
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("scout call past the cap = %+v %v, want block %q", blk, mutated, want)
	}
}

func TestGuardrails_ScoutFailureCap(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Map the scheduler"}})
	}
	dispatch := func() (adapter.ToolResult, error) {
		t.Helper()
		return e.engine.Execute(e.ctx, "discover_worker", "call-fail", json.RawMessage(fmt.Sprintf(`{"prompt":"Map the scheduler","stage":"discover","runId":%q}`, id)), nil)
	}
	e.set(func() { e.llmStatus = 500 })
	for i := range workflow.MaxScoutFailures {
		if blk, _ := call(); blk != nil {
			t.Fatalf("scout call %d before the failure cap = %+v", i+1, blk)
		}
		res, err := dispatch()
		if err == nil && !res.IsError {
			t.Fatalf("failed dispatch %d = %+v %v, want an error", i+1, res, err)
		}
	}
	if got := e.readState(id).ScoutFailures; got != workflow.MaxScoutFailures {
		t.Fatalf("persisted scout failures = %d, want %d", got, workflow.MaxScoutFailures)
	}
	if got := e.readState(id).ScoutCalls; got != 0 {
		t.Fatalf("persisted scout calls = %d, want 0", got)
	}
	want := fmt.Sprintf(workflow.ErrScoutFailCapFmt, workflow.MaxScoutFailures)
	blk, mutated := call()
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("scout call past the failure cap = %+v %v, want block %q", blk, mutated, want)
	}
	e.set(func() { e.llmStatus = 0 })
	res := e.handoff("# Blocked on scout failures", "blocked")
	if res.IsError || !res.Terminate {
		t.Fatalf("blocked handoff after the failure cap = %+v", res)
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("state after the blocked handoff = %+v", st)
	}
}

func TestGuardrails_ScoutFailureCapResetsOnNewResearchPass(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Map the scheduler"}})
	}
	dispatch := func() (adapter.ToolResult, error) {
		t.Helper()
		return e.engine.Execute(e.ctx, "discover_worker", "call-fail", json.RawMessage(fmt.Sprintf(`{"prompt":"Map the scheduler","stage":"discover","runId":%q}`, id)), nil)
	}
	e.set(func() { e.llmStatus = 500 })
	for i := range workflow.MaxScoutFailures {
		if blk, _ := call(); blk != nil {
			t.Fatalf("scout call %d = %+v", i+1, blk)
		}
		if res, err := dispatch(); err == nil && !res.IsError {
			t.Fatalf("failed dispatch %d = %+v %v", i+1, res, err)
		}
	}
	if blk, _ := call(); blk == nil || !blk.Block {
		t.Fatalf("scout call past the failure cap = %+v", blk)
	}
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"design","brief":"Use approach B"}`)
	must(t, err)
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageDesign {
		t.Fatalf("marker = %+v, want Design", marker)
	}
	_, err = e.execute("workflow_control", `{"action":"jump","stage":"research","brief":"Redo with focus"}`)
	must(t, err)
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageResearch {
		t.Fatalf("marker = %+v, want Research", marker)
	}
	st := e.readState(id)
	if st.ScoutFailures != 0 || st.ScoutCalls != 0 {
		t.Fatalf("scout counters on the new Research pass = %d/%d, want 0/0", st.ScoutCalls, st.ScoutFailures)
	}
	e.set(func() { e.llmStatus = 0 })
	if blk, mutated := call(); blk != nil || mutated == nil {
		t.Fatalf("new pass scout call = %+v %v", blk, mutated)
	}
}

func TestGuardrails_ScoutCallCapResetsOnNewResearchPass(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Map the scheduler"}})
	}
	for i := range workflow.MaxScoutCalls {
		if blk, _ := call(); blk != nil {
			t.Fatalf("scout call %d = %+v", i+1, blk)
		}
	}
	if blk, _ := call(); blk == nil || !blk.Block {
		t.Fatalf("scout call past the cap = %+v", blk)
	}
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"design","brief":"Use approach B"}`)
	must(t, err)
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageDesign {
		t.Fatalf("marker = %+v, want Design", marker)
	}
	_, err = e.execute("workflow_control", `{"action":"jump","stage":"research","brief":"Redo with focus"}`)
	must(t, err)
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageResearch {
		t.Fatalf("marker = %+v, want Research", marker)
	}
	if got := e.readState(id).ScoutCalls; got != 0 {
		t.Fatalf("scout calls on the new Research pass = %d, want 0", got)
	}
	for i := range workflow.MaxScoutCalls {
		if blk, _ := call(); blk != nil {
			t.Fatalf("new pass scout call %d = %+v", i+1, blk)
		}
	}
}

func TestGuardrails_RefineCallCap(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "refine_worker", Input: map[string]any{}})
	}
	if blk, _ := call(); blk == nil || blk.Reason != workflow.ErrImplementWorkerStage {
		t.Fatalf("refine call outside Execute = %+v, want stage block", blk)
	}
	e.advanceTo(workflow.StageExecute)
	for i := range workflow.MaxRefineCalls {
		blk, mutated := call()
		if blk != nil || mutated == nil || mutated["runId"] != id {
			t.Fatalf("refine call %d = %+v %v", i+1, blk, mutated)
		}
	}
	want := fmt.Sprintf(workflow.ErrRefineCapFmt, workflow.MaxRefineCalls)
	if blk, mutated := call(); blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("refine call past the cap = %+v %v, want block %q", blk, mutated, want)
	}
	if got := e.readState(id); got.RefineCalls != workflow.MaxRefineCalls || got.ImplementCalls != 0 {
		t.Fatalf("refine calls = %d, implement calls = %d; want %d and 0", got.RefineCalls, got.ImplementCalls, workflow.MaxRefineCalls)
	}
}

func TestGuardrails_ImplementCallCap(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "implement_worker", Input: map[string]any{"prompt": "Implement the plan"}})
	}
	for i := range workflow.MaxImplementCalls {
		blk, mutated := call()
		if blk != nil || mutated == nil || mutated["runId"] != id {
			t.Fatalf("implement call %d = %+v %v", i+1, blk, mutated)
		}
	}
	if got := e.readState(id).ImplementCalls; got != workflow.MaxImplementCalls {
		t.Fatalf("persisted implement calls = %d, want %d", got, workflow.MaxImplementCalls)
	}
	want := fmt.Sprintf(workflow.ErrImplementCapFmt, workflow.MaxImplementCalls, workflow.MaxImplementFailures)
	blk, mutated := call()
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("implement call past the cap = %+v %v, want block %q", blk, mutated, want)
	}
}

func TestGuardrails_ImplementFailureCap(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "implement_worker", Input: map[string]any{"prompt": "Implement the plan"}})
	}
	dispatch := func() (adapter.ToolResult, error) {
		t.Helper()
		return e.engine.Execute(e.ctx, "implement_worker", "call-fail", json.RawMessage(fmt.Sprintf(`{"prompt":"Implement the plan","runId":%q}`, id)), nil)
	}
	e.set(func() { e.llmStatus = 418; e.agyFailure = &adapter.Result{Code: 1, Stderr: "refused"} })
	for i := range workflow.MaxImplementFailures {
		if blk, _ := call(); blk != nil {
			t.Fatalf("implement call %d before the failure cap = %+v", i+1, blk)
		}
		res, err := dispatch()
		if err == nil && !res.IsError {
			t.Fatalf("failed implement dispatch %d = %+v %v, want an error", i+1, res, err)
		}
	}
	if got := e.readState(id).ImplementFailures; got != workflow.MaxImplementFailures {
		t.Fatalf("persisted implement failures = %d, want %d", got, workflow.MaxImplementFailures)
	}
	want := fmt.Sprintf(workflow.ErrImplementCapFmt, workflow.MaxImplementCalls, workflow.MaxImplementFailures)
	blk, mutated := call()
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("implement call past the failure cap = %+v %v, want block %q", blk, mutated, want)
	}
}

func TestGuardrails_ImplementSuccessResetsFailureStreak(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "implement_worker", Input: map[string]any{"prompt": "Implement the plan"}})
	}
	dispatch := func() (adapter.ToolResult, error) {
		t.Helper()
		return e.engine.Execute(e.ctx, "implement_worker", "call-impl", json.RawMessage(fmt.Sprintf(`{"prompt":"Implement the plan","runId":%q}`, id)), nil)
	}
	fail := func(label string) {
		t.Helper()
		e.set(func() { e.llmStatus = 418; e.agyFailure = &adapter.Result{Code: 1, Stderr: "refused"} })
		if blk, _ := call(); blk != nil {
			t.Fatalf("%s implement call = %+v", label, blk)
		}
		res, err := dispatch()
		if err == nil && !res.IsError {
			t.Fatalf("%s failed implement dispatch = %+v %v", label, res, err)
		}
	}
	fail("first")
	fail("second")
	e.set(func() { e.llmStatus = 0; e.agyFailure = nil })
	if blk, _ := call(); blk != nil {
		t.Fatalf("success implement call = %+v", blk)
	}
	res, err := dispatch()
	if err != nil || res.IsError {
		t.Fatalf("successful implement dispatch = %+v %v", res, err)
	}
	if got := e.readState(id).ImplementFailures; got != 0 {
		t.Fatalf("implement failures after success = %d, want 0", got)
	}
	fail("third")
	if got := e.readState(id).ImplementFailures; got != 1 {
		t.Fatalf("implement failures after one failure past success = %d, want 1", got)
	}
	if blk, mutated := call(); blk != nil || mutated == nil {
		t.Fatalf("implement call after a reset streak = %+v %v", blk, mutated)
	}
}

func TestGuardrails_WorkflowStartWithoutGit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stage string
	}{
		{"research", ""},
		{"design", "design"},
		{"plan", "plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.fake.SetCwd(t.TempDir())
			params := fmt.Sprintf(`{"task":%q`, startPrompt)
			if tc.stage != "" {
				params += fmt.Sprintf(`,"stage":%q,"context":"the findings it relies on"`, tc.stage)
			}
			params += "}"
			res, err := e.execute("workflow_start", params)
			must(t, err)
			if !res.Terminate || !strings.Contains(res.Text, coding.NoteExecuteNeedsGit) {
				t.Fatalf("workflow_start = %+v", res)
			}
		})
	}
	t.Run("execute", func(t *testing.T) {
		e := newEnv(t)
		e.fake.SetCwd(t.TempDir())
		_, err := e.execute("workflow_start", fmt.Sprintf(`{"task":%q,"stage":"execute","context":"the plan it relies on"}`, startPrompt))
		expectError(t, err, coding.ErrNoGitHead)
	})
}

func TestGuardrails_AutoStartWithoutGit(t *testing.T) {
	e := newEnv(t)
	e.engine.OnSessionStart(e.ctx)
	e.fake.SetCwd(t.TempDir())
	res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: startPrompt, Source: "interactive"})
	if res.Action != adapter.InputHandled || res.SendAfter == nil || res.SendAfter.Text != "/workflow" {
		t.Fatalf("OnInput = %+v", res)
	}
	e.expectNotify("info", "Opening a fresh Endmin Research session.")
}

// What a stage offers, its gate lets through: in Design, skills, questions,
// steps, Git and searches of the whole project.
func TestWhatAStageOffersItsGateAllows(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageDesign)
	for _, call := range []struct {
		tool  string
		input map[string]any
	}{
		{"read_skill", map[string]any{"name": "golang-performance"}},
		{workflow.AskUserTool, map[string]any{"question": "which?"}},
		{workflow.TodoTool, map[string]any{"items": []any{}}},
		{"git_inspect", map[string]any{"action": "status"}},
		{"read", map[string]any{"pattern": "stableHash"}},
		{"grep_search", map[string]any{"pattern": "stableHash"}},
	} {
		if !slices.Contains(coding.StageTools(workflow.StageDesign), call.tool) && call.tool != "read" {
			t.Errorf("Design does not offer %s", call.tool)
		}
		if block, _ := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: call.tool, Input: call.input}); block != nil {
			t.Errorf("Design refuses %s: %s", call.tool, block.Reason)
		}
	}
}

// kickoffText is a kickoff without the files it carries.
func kickoffText(message string) string {
	text, _, _ := strings.Cut(message, "\n\n<stage-contract")
	return text
}

func TestAnExecuteThatChangedNoFileEndsWithoutTheImplementer(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageExecute {
		t.Fatalf("marker = %+v, want Execute", marker)
	}
	if _, err := e.execute("workflow_handoff", `{"markdown":"## Changes\n- none\n## Checks\n- none\n## Deviations\n- none\n## Remaining risks\n- none","outcome":"done"}`); err != nil {
		t.Fatalf("a done Execute that changed no file was refused: %v", err)
	}
}

func TestASmallChangeIsNotRefined(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	for range 3 {
		e.advanceWithReceipt("advance")
		e.nextAuto()
		e.beginStage()
	}
	must(t, os.WriteFile(filepath.Join(e.project, "small.go"), []byte("package retry\n\nvar small = 1\n"), 0o600))
	res, err := e.execute("refine_worker", `{}`)
	if err != nil || !strings.HasPrefix(res.Text, "Refinement skipped") {
		t.Fatalf("refine_worker = %+v, %v; want it skipped for a three-line change", res, err)
	}
}

func TestARedoNoteGoesOnceTheRedoneStageHandsOff(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.beginStage()
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"research","brief":"Look at the retry path too"}`)
	must(t, err)
	note := filepath.Join(e.store.RunDir(id), workflow.RedoNote(workflow.StageResearch))
	e.nextAuto()
	e.beginStage()
	if got := e.readFile(note); !strings.Contains(got, "Look at the retry path too") {
		t.Fatalf("redo note = %q", got)
	}
	e.advanceWithReceipt("advance")
	e.nextAuto()
	if _, err := e.store.Stat(note); !os.IsNotExist(err) {
		t.Fatalf("the redo note outlived Research's handoff: %v", err)
	}
}

func TestGoingBackFromExecuteTellsTheStageWhatExecuteLeft(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	for range 3 {
		e.advanceWithReceipt("advance")
		e.nextAuto()
		e.beginStage()
	}
	must(t, os.WriteFile(filepath.Join(e.project, "backoff.go"), []byte("package retry\n"), 0o600))
	output := e.store.StageOutput(id, workflow.StageExecute)
	must(t, e.store.WriteFile(filepath.Join(output, "implement.md"), []byte("## Changes\n- backoff.go: added the backoff.\n\n## Checks\n- pass\n"), 0o600))
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"design","brief":"The backoff needs a cap the design never chose"}`)
	must(t, err)
	note := e.readFile(filepath.Join(e.store.RunDir(id), workflow.RedoNote(workflow.StageDesign)))
	for _, want := range []string{"The backoff needs a cap", "Files the run changed so far: backoff.go.", "backoff.go: added the backoff."} {
		if !strings.Contains(note, want) {
			t.Fatalf("redo note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "## Checks") {
		t.Fatalf("the record carries more than the pass's changes:\n%s", note)
	}
}

func TestGuardrails_AModelErrorHoldsTheStageForTheNextMessage(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageDesign)
	base := len(e.messages())

	e.fake.SetLastAssistantStop("error")
	for range 3 {
		e.settle()
	}
	if got := e.messages()[base:]; len(got) != 0 {
		t.Fatalf("a failed model must not be nudged: %+v", got)
	}
	e.expectNotify("warning", "The model stopped Design with an error. Your next message continues the stage.")
	st := e.readState(id)
	if st.Stage != workflow.StageDesign || st.Outcome != "" || st.Recoveries != 0 || st.Escalated {
		t.Fatalf("a model error must leave Design as it was: %+v", st)
	}

	e.fake.SetLastAssistantStop("stop")
	e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "switched to gemini, go on", Source: coding.SourceInteractive})
	e.handoff("# Design", "advance")
	e.nextAuto()
	if st := e.readState(id); st.Stage != workflow.StagePlan {
		t.Fatalf("the next message must carry Design on: %+v", st)
	}
}

func TestALongTaskIsAcceptedWithANote(t *testing.T) {
	e := newEnv(t)
	res, err := e.execute("workflow_start", `{"task":"`+strings.Repeat("a", workflow.HandoffBytes+1)+`"}`)
	must(t, err)
	if !res.Terminate || !strings.Contains(res.Text, "over its limit of 16384. It was accepted") {
		t.Fatalf("a long task = %+v", res)
	}
}

func TestEachExecutePassWaitsForADistinctReviewer(t *testing.T) {
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.4", "zai/glm-5.3-flash"}
	e := newEnvWithModels(t, cfg)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	var seen []string
	e.set(func() {
		e.llmScript = func(_ int, request map[string]any) string {
			if testkit.LLMStage(request) == "implement" {
				if err := os.WriteFile(filepath.Join(e.project, "cache.go"), []byte("package retry\n"+strings.Repeat("// cache\n", 80)), 0600); err != nil {
					t.Error(err)
				}
				return testkit.LLMSubmit("## Changes\nAdded cache.go.\n\n## Checks\nRan focused tests.", "done")
			}
			seen = append(seen, e.reviewSaw(id, request))
			return testkit.LLMSubmit("## Verdict\nchanges\n\n## Findings\ncache.go:1 missing key handling.", "changes")
		}
	})
	first, err := e.execute("implement_worker", `{"prompt":"Implement the cache step"}`)
	must(t, err)
	if !strings.Contains(first.Text, "missing key handling") || e.readState(id).PassReviewPending == "" {
		t.Fatalf("first review: %+v", first)
	}
	done, err := e.execute("workflow_handoff", `{"markdown":"I approve","outcome":"done"}`)
	must(t, err)
	if !done.IsError || !strings.Contains(done.Text, "missing key handling") {
		t.Fatalf("primary bypassed review: %+v", done)
	}
	e.set(func() {
		e.llmScript = func(_ int, request map[string]any) string {
			if testkit.LLMStage(request) == "review" {
				seen = append(seen, e.reviewSaw(id, request))
				return testkit.LLMSubmit("## Verdict\napprove\n\n## Findings\nnone", "approve")
			}
			return testkit.LLMSubmit("## Changes\nFixed it.\n\n## Checks\nRan focused tests.", "done")
		}
	})
	fix, err := e.execute("implement_worker", `{"prompt":"Fix the key handling"}`)
	must(t, err)
	if !strings.Contains(fix.Text, "Reviewer approved") || e.readState(id).PassReviewPending != "" {
		t.Fatalf("fix review: %+v", fix)
	}
	refined, err := e.execute("refine_worker", `{}`)
	must(t, err)
	if !strings.Contains(refined.Text, "Reviewer approved") {
		t.Fatalf("refinement review: %+v", refined)
	}
	for _, req := range e.llmRequests {
		if testkit.LLMStage(req) == "review" && req["model"] != "glm-5.3-flash" {
			t.Fatalf("review used %v", req["model"])
		}
	}
	if len(seen) != 3 || !strings.Contains(seen[0], "Implement the cache step") || !strings.Contains(seen[0], "+package retry") || !strings.Contains(seen[0], "Ran focused tests") || !strings.Contains(seen[1], "missing key handling") {
		t.Fatalf("reviews saw: %v", seen)
	}
}

func TestPassReviewCannotFallBackToPrimary(t *testing.T) {
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.4"}
	e := newEnvWithModels(t, cfg)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	res, err := e.execute("implement_worker", `{"prompt":"Implement the cache step"}`)
	must(t, err)
	if !strings.Contains(res.Text, "distinct from the active primary") || e.readState(id).PassReviewPending == "" {
		t.Fatalf("pass without independent reviewer: %+v", res)
	}
}

func TestAPassReviewSeesOnlyFilesNoReviewApproved(t *testing.T) {
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.3-flash"}
	e := newEnvWithModels(t, cfg)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	step, verdict := "", "approve"
	var seen []string
	e.set(func() {
		e.llmScript = func(_ int, request map[string]any) string {
			if testkit.LLMStage(request) == "implement" {
				name := step + ".go"
				if err := os.WriteFile(filepath.Join(e.project, name), []byte("package retry\n// "+name+"\n"), 0600); err != nil {
					t.Error(err)
				}
				return testkit.LLMSubmit("## Changes\nAdded "+name+".\n\n## Checks\nRan focused tests.", "done")
			}
			seen = append(seen, e.reviewSaw(id, request))
			return testkit.LLMSubmit("## Verdict\n"+verdict+"\n\n## Findings\nnone", verdict)
		}
	})
	for _, step = range []string{"one", "two", "three"} {
		if step == "two" {
			verdict = "changes"
		} else {
			verdict = "approve"
		}
		_, err := e.execute("implement_worker", `{"prompt":"Implement step `+step+`"}`)
		must(t, err)
	}
	prompts := seen
	if len(prompts) != 3 {
		t.Fatalf("%d reviews", len(prompts))
	}
	if strings.Contains(prompts[1], "// one.go") || !strings.Contains(prompts[1], "// two.go") {
		t.Fatalf("the second review must show only its own pass: %s", prompts[1])
	}
	if strings.Contains(prompts[2], "// one.go") || !strings.Contains(prompts[2], "// two.go") || !strings.Contains(prompts[2], "// three.go") {
		t.Fatalf("the third review must keep the blocked pass: %s", prompts[2])
	}
	if files := e.readState(id).PassReviewFiles; len(files) != 0 {
		t.Fatalf("approved files stay pending: %v", files)
	}
}

func TestAPassResultNamesItsFilesAndCarriesOnlyTheLastRequestedChanges(t *testing.T) {
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.3-flash"}
	e := newEnvWithModels(t, cfg)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	step, verdict, findings := "", "", ""
	var seen []string
	e.set(func() {
		e.llmScript = func(_ int, request map[string]any) string {
			if testkit.LLMStage(request) == "implement" {
				name := step + ".go"
				if err := os.WriteFile(filepath.Join(e.project, name), []byte("package retry\n// "+name+"\n"), 0600); err != nil {
					t.Error(err)
				}
				return testkit.LLMSubmit("## Changes\nAdded "+name+" with report-"+step+".\n\n## Checks\nRan focused tests.", "done")
			}
			seen = append(seen, e.reviewSaw(id, request))
			return testkit.LLMSubmit("## Verdict\n"+verdict+"\n\n## Findings\n"+findings, verdict)
		}
	})
	var results []string
	for _, pass := range []struct{ step, verdict, findings string }{
		{"one", "changes", "fix-one"},
		{"two", "blocked", "blocked-two"},
		{"three", "blocked", "blocked-three"},
	} {
		step, verdict, findings = pass.step, pass.verdict, pass.findings
		res, err := e.execute("implement_worker", `{"prompt":"Implement step `+step+`"}`)
		must(t, err)
		results = append(results, res.Text)
	}
	last := results[2]
	if strings.Contains(last, "blocked-two") || !strings.Contains(last, "blocked-three") || strings.Count(last, "fix-one") != 1 {
		t.Fatalf("third result = %s, want its own report and the requested changes once, without the second", last)
	}
	if strings.Contains(last, "report-three") || !strings.Contains(last, "three.go") {
		t.Fatalf("third result = %s, want the changed file and the report left in its file", last)
	}
	if !strings.Contains(seen[2], "report-three") {
		t.Fatalf("the reviewer did not get the implementer's report: %s", seen[2])
	}
}

// reviewSaw is a review's prompt with the handoff and diff it was handed as
// files.
func (e *env) reviewSaw(id string, request map[string]any) string {
	saw := fmt.Sprint(request["messages"])
	for _, name := range []string{"review-handoff.md", "review-diff.patch"} {
		if data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), name)); err == nil {
			saw += "\n" + string(data)
		}
	}
	return saw
}

func TestGuardrails_StartFromABrief(t *testing.T) {
	prior := &adapter.Finished{Workflow: "coding", RunID: "run-prior1", Outcome: adapter.OutcomeDone, Report: "## Findings\nSplit the scheduler."}
	for _, tc := range []struct {
		entry      string
		stage      int
		prior      *adapter.Finished
		context    string
		wantSeed   string
		wantEarly  bool
		wantErrFmt string
	}{
		{entry: "", stage: workflow.StageResearch},
		{entry: "research", stage: workflow.StageResearch, prior: prior, wantEarly: true},
		{entry: "design", stage: workflow.StageDesign, prior: prior, context: "Keep the public API.", wantSeed: "## Findings\nSplit the scheduler.\n\nKeep the public API."},
		{entry: "Plan", stage: workflow.StagePlan, context: "Use a clock interface.", wantSeed: "Use a clock interface."},
		{entry: "design", wantErrFmt: coding.NeedsContextFmt},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			e := newEnv(t)
			e.fake.SetIdle(true)
			err := e.engine.Start(e.ctx, adapter.Brief{Task: startPrompt, Entry: tc.entry, Context: tc.context, Prior: tc.prior})
			if tc.wantErrFmt != "" {
				expectError(t, err, fmt.Sprintf(tc.wantErrFmt, "Design"))
				return
			}
			must(t, err)
			id := e.runID()
			if marker := e.marker(); marker.ID != id || marker.Stage != tc.stage {
				t.Fatalf("marker = %+v, want stage %d", marker, tc.stage)
			}
			if tc.wantSeed != "" {
				if got := e.readFile(e.store.ArtifactPath(id, tc.stage-1)); got != tc.wantSeed+"\n" {
					t.Fatalf("previous handoff = %q, want %q", got, tc.wantSeed)
				}
			}
			_, err = e.store.Stat(filepath.Join(e.store.RunDir(id), workflow.EarlierRunNote))
			if got := err == nil; got != tc.wantEarly {
				t.Fatalf("earlier-run note present = %v, want %v", got, tc.wantEarly)
			}
		})
	}
}

func TestGuardrails_RunHandsBackWhenItEnds(t *testing.T) {
	t.Run("done", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
		e.handoff("Nothing to change.", "done")
		e.nextAuto()
		if len(e.finished) != 1 || e.finished[0].RunID != id || e.finished[0].Outcome != adapter.OutcomeDone || !strings.Contains(e.finished[0].Report, "Nothing to change.") {
			t.Fatalf("finished = %+v", e.finished)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		_, err := e.execute("workflow_control", `{"action":"stop"}`)
		must(t, err)
		if len(e.finished) != 1 || e.finished[0].RunID != id || e.finished[0].Outcome != adapter.OutcomeStopped {
			t.Fatalf("finished = %+v", e.finished)
		}
	})
	t.Run("advancing is not the end", func(t *testing.T) {
		e := newEnv(t)
		e.startResearch(startPrompt)
		e.advanceTo(workflow.StageDesign)
		if len(e.finished) != 0 {
			t.Fatalf("a run that goes on must not hand back: %+v", e.finished)
		}
	})
}
