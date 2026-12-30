package coding_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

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
	if design.SessionID != e.fake.SessionID() || design.SessionID == researchSession || design.Stage != workflow.StagePlan || design.Outcome != "" || design.Recoveries != 0 {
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
	e.expectActive("read", "run_program", "edit", "write", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker")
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
	e.expectActive("read", "run_program", "edit", "write", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker")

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

func TestGuardrails_WorkflowHandoffRecoverAndEscalate(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)

	e.handoff("# Blocked evidence", "blocked")
	session := e.fake.SessionID()
	e.nextAuto()
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "recovery-1.md")); !strings.HasPrefix(got, handoffMarkdown(t, workflow.StageExecute, "# Blocked evidence")+"\n\n## Run record at this recovery\n") {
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
	e.expectActive("read", "run_program", "edit", "write", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker")
	must(t, os.WriteFile(filepath.Join(e.project, "progress.go"), []byte("package progress\n"), 0o600))
	_, err = e.store.WriteNote(id, "touched.txt", "progress.go\n")
	must(t, err)

	e.handoff("# Blocked again", "blocked")
	e.nextAuto()
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "recovery-2.md")); !strings.HasPrefix(got, handoffMarkdown(t, workflow.StageExecute, "# Blocked again")+"\n\n## Run record at this recovery\n") {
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
	e.expectNotify("warning", fmt.Sprintf(coding.NotifyEscalatedFmt, e.store.ArtifactPath(id, 3)))

	e.say("Use approach D")
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "overrides.md")); !isOverride(got, "Execute", "Use approach D") {
		t.Fatalf("overrides.md = %q", got)
	}
	e.expectMessage("/workflow-next", true)
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", ""))
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "recovery-3.md")); !strings.HasPrefix(got, handoffMarkdown(t, workflow.StageExecute, "# Blocked thrice")+"\n\n## Run record at this recovery\n") {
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
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "overrides.md")); !isOverride(got, "Research", "Prefer approach B") {
		t.Fatalf("overrides.md = %q", got)
	}
	e.expectMessage("/workflow-next --auto", true)
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	st := e.readState(id)
	if st.Paused || st.Stage != workflow.StagePlan {
		t.Fatalf("the message must apply the saved outcome: %+v", st)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Plan")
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
	if marker := e.marker(); marker.Stage != workflow.StagePlan {
		t.Fatalf("marker = %+v, want Plan after the lock is released", marker)
	}
}

func TestGuardrails_WorkflowControl(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"research"}`)
	expectError(t, err, workflow.ErrJumpCurrentStage)
	_, err = e.execute("workflow_control", `{"action":"jump","stage":"execute"}`)
	expectError(t, err, workflow.JumpNeedsBriefText(workflow.StageName(workflow.StageExecute)))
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
	if marker := e.marker(); marker.Stage != workflow.StagePlan {
		t.Fatalf("marker = %+v, want Plan", marker)
	}

	res, err = e.execute("workflow_control", `{"action":"jump","stage":"research","brief":"Redo with focus"}`)
	must(t, err)
	if res.Text != "Switching to Research when this turn settles. Stop now." || !res.Terminate {
		t.Fatalf("jump back = %+v", res)
	}
	if got := e.readFile(filepath.Join(e.store.RunDir(id), workflow.RedoNote(workflow.Stages[workflow.StageResearch]))); got != "- Redo with focus\n" {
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
	e.expectActive("read", "run_program", "edit", "write", "discover_worker", "implement_worker")
	_, err = e.execute("workflow_control", `{"action":"pause"}`)
	expectError(t, err, "No active workflow stage here. For new work use workflow_start.")
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "run_program", Input: map[string]any{"argv": []string{"ls"}}})
	if blk != nil || mutated != nil {
		t.Fatalf("gating must stop once the stage is closed: %+v %v", blk, mutated)
	}
	e.engine.OnSessionStart(e.ctx)
	e.expectStatus("Endmin " + id + ": closed; chat freely")
	e.expectActive("read", "run_program", "edit", "write", "discover_worker", "implement_worker")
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
	expectPass("read", map[string]any{"path": researchFile})
	expectPass("read", map[string]any{"path": "@" + researchFile})
	expectPass("read", map[string]any{"path": e.store.ContractPath(0)})
	expectPass("read", map[string]any{"path": runDir})
	expectBlock("read", map[string]any{"path": filepath.Join(e.project, ".git", "config")}, workflow.ErrReadResearchBlocked)
	expectBlock("read", map[string]any{"path": filepath.Join(runDir, "cwd.txt")}, workflow.ErrReadRunBookkeeping)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "notes.md")
	must(t, os.WriteFile(outsideFile, []byte("notes\n"), 0o600))
	expectPass("read", map[string]any{"path": outsideFile})
	expectPass("web_search", map[string]any{"query": "go 1.26 release notes"})
	expectPass("fetch_content", map[string]any{"url": "https://example.com"})
	expectPass("grep", map[string]any{"path": outsideDir})
	expectPass("find", map[string]any{"path": outsideDir})
	expectPass("ls", map[string]any{"path": outsideDir})
	expectPass("grep", map[string]any{"path": e.project})
	expectBlock("find", map[string]any{"path": filepath.Dir(e.project)}, workflow.ErrListResearchBlocked)
	expectPass("ls", map[string]any{})
	expectBlock("grep", map[string]any{"path": 5}, workflow.ErrPreExecuteToolBlocked)
	expectBlock("run_program", map[string]any{"argv": []string{"ls"}}, workflow.ErrPreExecuteToolBlocked)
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
	expectPass("read", map[string]any{"path": researchFile})
	expectBlock("read", map[string]any{"path": ".git/config"}, workflow.ErrReadStageBlocked)
	expectBlock("read", map[string]any{"path": filepath.Join(runDir, "cwd.txt")}, workflow.ErrReadRunBookkeeping)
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

	blk, mutated = call("implement_worker", map[string]any{"prompt": "x", "extra": true})
	if blk != nil || !equalJSON(mutated, map[string]any{"prompt": "x", "extra": true, "runId": id}) {
		t.Fatalf("implement_worker binding = %+v %v", blk, mutated)
	}
	expectBlock("edit", map[string]any{"path": filepath.Join(runDir, "04_execute", "output", "execution.md")}, workflow.ErrNativeVirtual)
	expectBlock("write", map[string]any{"path": "@" + researchFile}, workflow.ErrNativeVirtual)
	expectPass("read", map[string]any{"path": researchFile})
	expectBlock("read", map[string]any{"path": filepath.Join(runDir, "cwd.txt")}, workflow.ErrReadRunBookkeeping)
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
	expectPass("run_program", map[string]any{"argv": []string{"go", "test", "./..."}})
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

func TestGuardrails_MissingHandoffRepairsOnceWithoutNewCall(t *testing.T) {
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
	if count() != 1 {
		t.Fatalf("repairs = %d, want one without a new tool call", count())
	}
	e.settle()
	if count() != 1 {
		t.Fatalf("no second repair expected: %+v", e.messages()[base:])
	}
	if st := e.readState(id); st.Outcome != "" || !st.Escalated {
		t.Fatalf("state = %+v, want a pause", st)
	}

	e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "continue", Source: coding.SourceInteractive})
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	e.handoff("# Findings", "advance")
	e.settleAborted()
	if count() != 1 {
		t.Fatalf("an interrupted settle must not advance: %+v", e.messages()[base:])
	}
	e.expectNotify("warning", "The autonomous workflow stopped because the turn was interrupted. Your next message continues it.")
	e.settle()
	e.expectMessage("/workflow-next --auto", true)
	if count() != 2 {
		t.Fatalf("the next turn must apply the saved outcome, not repair: %+v", e.messages()[base:])
	}

	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	e.beginStage()
	base = len(e.messages())
	e.fake.SetLastAssistantStop("stop")
	e.settle()
	e.settle()
	e.settle()
	if got := len(e.messages()) - base; got != 1 {
		t.Fatalf("a fresh stage session starts with a fresh repair: %d messages", got)
	}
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
		if got := e.readFile(filepath.Join(e.store.RunDir(e.runID()), "overrides.md")); !isOverride(got, "Research", "Prefer approach B") {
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
		spec.Home:     {"zai/glm-5.3-flash"},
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

	if res := e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "The stage ended without a handoff.", Source: "extension"}); res.Action != "" {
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

func TestGuardrails_ScoutRepeatedPromptIsRefused(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func(prompt string) (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": prompt}})
	}
	for i := range 20 {
		prompt := fmt.Sprintf("Map area %c", 'a'+i)
		blk, mutated := call(prompt)
		if blk != nil || mutated == nil || mutated["stage"] != "discover" || mutated["runId"] != id {
			t.Fatalf("scout call %d = %+v %v", i+1, blk, mutated)
		}
	}
	blk, mutated := call("Map area d")
	if blk == nil || !blk.Block || blk.Reason != workflow.ErrScoutRepeat || mutated != nil {
		t.Fatalf("repeated scout prompt = %+v %v, want block %q", blk, mutated, workflow.ErrScoutRepeat)
	}
	blk, mutated = call("Map area 3")
	if blk != nil {
		t.Fatalf("numeric scout prompt = %+v %v, want allowance", blk, mutated)
	}
	blk, mutated = call("Map area 21")
	if blk == nil || !blk.Block || blk.Reason != workflow.ErrScoutRepeat || mutated != nil {
		t.Fatalf("prompt differing only in digits = %+v %v, want block %q", blk, mutated, workflow.ErrScoutRepeat)
	}
}

func TestGuardrails_ScoutAllowsExecute(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	for i := range 10 {
		blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Where is BindTask?"}})
		if blk != nil || mutated == nil || mutated["prompt"] != "Where is BindTask?" {
			t.Fatalf("execute scout call %d = %+v %v", i+1, blk, mutated)
		}
		if _, present := mutated["stage"]; present {
			t.Fatalf("execute scout call %d must not bind a stage: %v", i+1, mutated)
		}
	}
}

func TestGuardrails_ScoutSeparateRuns(t *testing.T) {
	e := newEnv(t)
	first := e.startResearch(startPrompt)
	call := func(prompt string) (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": prompt}})
	}
	if blk, _ := call("Map it"); blk != nil {
		t.Fatalf("run %s first scout call = %+v", first, blk)
	}
	if blk, _ := call("Map it"); blk == nil || !blk.Block {
		t.Fatalf("run %s must refuse the repeated prompt: %+v", first, blk)
	}

	_, err := e.execute("workflow_control", `{"action":"stop"}`)
	must(t, err)
	must(t, e.engine.Start(e.ctx, adapter.Brief{Task: "Second research run"}))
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
	if blk, mutated := call("Map it"); blk != nil || mutated == nil || mutated["runId"] != second {
		t.Fatalf("run %s scout call = %+v %v", second, blk, mutated)
	}
}

func TestGuardrails_ScoutPromptPersistsAcrossRuntimeReset(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": "Map the scheduler"}})
	}
	if blk, _ := call(); blk != nil {
		t.Fatalf("scout call = %+v", blk)
	}
	e.engine.OnSessionStart(e.ctx)
	blk, mutated := call()
	if blk == nil || !blk.Block || blk.Reason != workflow.ErrScoutRepeat || mutated != nil {
		t.Fatalf("scout call after runtime reset = %+v %v, want block %q", blk, mutated, workflow.ErrScoutRepeat)
	}
}

func TestGuardrails_ScoutRepeatedFailureStopsDispatch(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func(prompt string) (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": prompt}})
	}
	dispatch := func(prompt string) (adapter.ToolResult, error) {
		t.Helper()
		return e.engine.Execute(e.ctx, "discover_worker", "call-fail", json.RawMessage(fmt.Sprintf(`{"prompt":%q,"stage":"discover","runId":%q,"model":"missing-model"}`, prompt, id)), nil)
	}
	if blk, _ := call("Map the scheduler"); blk != nil {
		t.Fatalf("first scout call = %+v", blk)
	}
	if res, err := dispatch("Map the scheduler"); err == nil && !res.IsError {
		t.Fatalf("first failed dispatch = %+v %v, want an error", res, err)
	}
	if blk, _ := call("Map the router"); blk != nil {
		t.Fatalf("second scout call = %+v", blk)
	}
	res, err := dispatch("Map the router")
	if err == nil && !res.IsError {
		t.Fatalf("second failed dispatch = %+v %v, want an error", res, err)
	}
	blk, mutated := call("Map the cache")
	if blk == nil || !blk.Block || blk.Reason != workflow.ErrScoutStalled || mutated != nil {
		t.Fatalf("scout call after a repeated failure = %+v %v, want block %q", blk, mutated, workflow.ErrScoutStalled)
	}
	res = e.handoff("# Blocked on scout failures", "blocked")
	if res.IsError || !res.Terminate {
		t.Fatalf("blocked handoff after repeated scout failures = %+v", res)
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("state after the blocked handoff = %+v", st)
	}
}

func TestGuardrails_ScoutRepeatedReportStopsDispatch(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func(prompt string) (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": prompt}})
	}
	dispatch := func(prompt string) (adapter.ToolResult, error) {
		t.Helper()
		return e.engine.Execute(e.ctx, "discover_worker", "call-report", json.RawMessage(fmt.Sprintf(`{"prompt":%q,"stage":"discover","runId":%q}`, prompt, id)), nil)
	}
	if blk, _ := call("Map the scheduler"); blk != nil {
		t.Fatalf("first scout call = %+v", blk)
	}
	if res, err := dispatch("Map the scheduler"); err != nil || res.IsError {
		t.Fatalf("first scout dispatch = %+v %v, want a report", res, err)
	}
	if blk, _ := call("Map the router"); blk != nil {
		t.Fatalf("second scout call = %+v", blk)
	}
	if res, err := dispatch("Map the router"); err != nil || res.IsError {
		t.Fatalf("second scout dispatch = %+v %v, want a report", res, err)
	}
	blk, mutated := call("Map the cache")
	if blk == nil || !blk.Block || blk.Reason != workflow.ErrScoutStalled || mutated != nil {
		t.Fatalf("scout call after a repeated report = %+v %v, want block %q", blk, mutated, workflow.ErrScoutStalled)
	}
}

func TestGuardrails_ScoutStopResetsOnNewResearchPass(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	call := func(prompt string) (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "discover_worker", Input: map[string]any{"prompt": prompt}})
	}
	dispatch := func(prompt string) (adapter.ToolResult, error) {
		t.Helper()
		return e.engine.Execute(e.ctx, "discover_worker", "call-fail", json.RawMessage(fmt.Sprintf(`{"prompt":%q,"stage":"discover","runId":%q,"model":"missing-model"}`, prompt, id)), nil)
	}
	if blk, _ := call("Map one"); blk != nil {
		t.Fatalf("first scout call = %+v", blk)
	}
	if res, err := dispatch("Map one"); err == nil && !res.IsError {
		t.Fatalf("first failed dispatch = %+v %v", res, err)
	}
	if blk, _ := call("Map two"); blk != nil {
		t.Fatalf("second scout call = %+v", blk)
	}
	if res, err := dispatch("Map two"); err == nil && !res.IsError {
		t.Fatalf("second failed dispatch = %+v %v", res, err)
	}
	if blk, _ := call("Map three"); blk == nil || !blk.Block {
		t.Fatalf("scout call after a repeated failure = %+v", blk)
	}
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"plan","brief":"Use approach B"}`)
	must(t, err)
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StagePlan {
		t.Fatalf("marker = %+v, want Plan", marker)
	}
	_, err = e.execute("workflow_control", `{"action":"jump","stage":"research","brief":"Redo with focus"}`)
	must(t, err)
	e.nextAuto()
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageResearch {
		t.Fatalf("marker = %+v, want Research", marker)
	}
	if blk, mutated := call("Map one"); blk != nil || mutated == nil {
		t.Fatalf("new pass scout call = %+v %v", blk, mutated)
	}
}

func passTestEnv(t *testing.T, script func(e *env, pass int, stage string) string) (*env, string) {
	t.Helper()
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.3-flash"}
	e := newEnvWithModels(t, cfg)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	pass := 0
	e.set(func() {
		e.llmScript = func(_ int, request map[string]any) string {
			if call := inspectPatch(request); call != "" {
				return call
			}
			stage := testkit.LLMStage(request)
			if stage == "implement" {
				pass++
			}
			return script(e, pass, stage)
		}
	})
	return e, id
}

func reviewSubmit(verdict, findings string) string {
	return testkit.LLMSubmit("## Verdict\n"+verdict+"\n\n## Findings\n"+findings, verdict)
}

func longText(lines int) string {
	return strings.Repeat("cache line\n", lines)
}

func allowedToolCall(t *testing.T, e *env, tool string, input map[string]any, id string) {
	t.Helper()
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: tool, Input: input})
	if blk != nil || mutated == nil || mutated["runId"] != id {
		t.Fatalf("%s call = %+v %v, want allowed for run %s", tool, blk, mutated, id)
	}
}

func TestASmallChangeThatLeavesUnusedCodeIsRefined(t *testing.T) {
	var refined string
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			return reviewSubmit("approve", "Checked the contents of retry.go.")
		}
		if pass == 1 {
			if err := os.WriteFile(filepath.Join(e.project, "retry.go"), []byte("package retry\n\nfunc leftBehind() {}\n"), 0o600); err != nil {
				t.Error(err)
			}
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	e.set(func() {
		script := e.llmScript
		e.llmScript = func(n int, request map[string]any) string {
			if testkit.LLMStage(request) == "implement" {
				refined = fmt.Sprint(request)
			}
			return script(n, request)
		}
	})
	allowedToolCall(t, e, "implement_worker", map[string]any{"prompt": "Implement the change"}, id)
	if res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`); err != nil || res.IsError {
		t.Fatalf("implement pass = %+v, %v", res, err)
	}
	allowedToolCall(t, e, "refine_worker", map[string]any{}, id)
	if res, err := e.execute("refine_worker", `{}`); err != nil || res.IsError {
		t.Fatalf("refine pass = %+v, %v", res, err)
	}
	if !strings.Contains(refined, "retry.go:3-3 func leftBehind") {
		t.Fatalf("the refine pass was not given the unused function:\n%s", refined)
	}
}

func TestGuardrails_RefineStallsWhenItChangesNothing(t *testing.T) {
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			return reviewSubmit("approve", "Checked the contents of cache.txt.")
		}
		if pass == 1 {
			if err := os.WriteFile(filepath.Join(e.project, "cache.txt"), []byte(longText(80)), 0o600); err != nil {
				t.Error(err)
			}
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	allowedToolCall(t, e, "implement_worker", map[string]any{"prompt": "Implement the change"}, id)
	res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("implement pass = %+v", res)
	}
	allowedToolCall(t, e, "refine_worker", map[string]any{}, id)
	res, err = e.execute("refine_worker", `{}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("refine pass = %+v", res)
	}
	st := e.readState(id)
	if st.RefineCalls != 1 || st.Stalled != "" {
		t.Fatalf("refine passes=%d stalled=%q, want the refine pass to leave the run unstalled", st.RefineCalls, st.Stalled)
	}
	want := fmt.Sprintf(workflow.ErrRefineCapFmt, "the tree did not change")
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "refine_worker", Input: map[string]any{}})
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("refine call after the stall = %+v %v, want block %q", blk, mutated, want)
	}
	allowedToolCall(t, e, "implement_worker", nil, id)
}

func TestGuardrails_FailedRefinePassDoesNotStall(t *testing.T) {
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			return reviewSubmit("approve", "Checked the contents of cache.txt.")
		}
		if err := os.WriteFile(filepath.Join(e.project, "cache.txt"), []byte(longText(80)), 0o600); err != nil {
			t.Error(err)
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	allowedToolCall(t, e, "implement_worker", nil, id)
	res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("implement pass = %+v", res)
	}
	e.set(func() { e.llmStatus = 418; e.agyFailure = &adapter.Result{Code: 1, Stderr: "refused"} })
	allowedToolCall(t, e, "refine_worker", nil, id)
	res, err = e.execute("refine_worker", `{}`)
	if err == nil && !res.IsError {
		t.Fatalf("failed refine pass = %+v %v, want an error", res, err)
	}
	st := e.readState(id)
	if st.RefineCalls != 1 || st.Stalled != "" {
		t.Fatalf("refine passes=%d stalled=%q, want a failed refine pass to leave the run unstalled", st.RefineCalls, st.Stalled)
	}
}

func TestGuardrails_TwoFailedRefinePassesOnOneTreeStall(t *testing.T) {
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			return reviewSubmit("approve", "Checked the contents of cache.txt.")
		}
		if err := os.WriteFile(filepath.Join(e.project, "cache.txt"), []byte(longText(80)), 0o600); err != nil {
			t.Error(err)
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	allowedToolCall(t, e, "implement_worker", nil, id)
	res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("implement pass = %+v", res)
	}
	e.set(func() { e.llmStatus = 418; e.agyFailure = &adapter.Result{Code: 1, Stderr: "refused"} })
	for i := range 2 {
		allowedToolCall(t, e, "refine_worker", nil, id)
		res, err = e.execute("refine_worker", `{}`)
		if err == nil && !res.IsError {
			t.Fatalf("failed refine pass %d = %+v %v, want an error", i+1, res, err)
		}
	}
	st := e.readState(id)
	if st.RefineCalls != 2 || st.Stalled != "" {
		t.Fatalf("refine passes=%d stalled=%q, want two failed refine passes to leave the run unstalled", st.RefineCalls, st.Stalled)
	}
	want := fmt.Sprintf(workflow.ErrRefineCapFmt, "the tree did not change")
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "refine_worker"})
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("refine call after failed passes on one tree = %+v %v, want block %q", blk, mutated, want)
	}
	if blk, _ := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "implement_worker"}); blk != nil {
		t.Fatalf("implement call after failed refine passes = %+v, want allowed", blk)
	}
}

func TestGuardrails_RefineStallsWhenItsTreeRepeats(t *testing.T) {
	bodies := []string{longText(80), longText(81), longText(80)}
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			return reviewSubmit("approve", "Checked the contents of cache.txt.")
		}
		body := longText(79)
		if pass > 1 {
			body = bodies[pass-2]
		}
		if err := os.WriteFile(filepath.Join(e.project, "cache.txt"), []byte(body), 0o600); err != nil {
			t.Error(err)
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	allowedToolCall(t, e, "implement_worker", map[string]any{"prompt": "Implement the change"}, id)
	res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("implement pass = %+v", res)
	}
	for i := range 3 {
		allowedToolCall(t, e, "refine_worker", map[string]any{}, id)
		res, err = e.execute("refine_worker", `{}`)
		must(t, err)
		if res.IsError {
			t.Fatalf("refine pass %d = %+v", i+1, res)
		}
	}
	st := e.readState(id)
	if st.RefineCalls != 3 || st.Stalled != "" {
		t.Fatalf("refine passes=%d stalled=%q, want the repeated refine tree to leave the run unstalled", st.RefineCalls, st.Stalled)
	}
	want := fmt.Sprintf(workflow.ErrRefineCapFmt, "the refine tree repeated")
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "refine_worker", Input: map[string]any{}})
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("refine call after the repeated tree = %+v %v, want block %q", blk, mutated, want)
	}
	allowedToolCall(t, e, "implement_worker", nil, id)
}

func TestGuardrails_VerificationReturnsChangesAfterANoOpRefine(t *testing.T) {
	reviews := 0
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			reviews++
			if reviews <= 2 {
				return reviewSubmit("approve", "Checked the contents of cache.go.")
			}
			return reviewSubmit("changes", "cache.go:1 needs a key")
		}
		if pass == 1 {
			if err := os.WriteFile(filepath.Join(e.project, "cache.go"), []byte(longText(80)), 0o600); err != nil {
				t.Error(err)
			}
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	allowedToolCall(t, e, "implement_worker", nil, id)
	res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("implement pass = %+v", res)
	}
	allowedToolCall(t, e, "refine_worker", nil, id)
	res, err = e.execute("refine_worker", `{}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("refine pass = %+v", res)
	}
	res, err = e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: added the cache.")))
	must(t, err)
	if !res.IsError || !strings.Contains(res.Text, "found work left") || !strings.Contains(res.Text, "needs a key") {
		t.Fatalf("done handoff = %+v, want the verification findings sent back for a fix", res)
	}
	if st := e.readState(id); st.Stalled != "" {
		t.Fatalf("stalled=%q after a no-op refine, want the run unstalled", st.Stalled)
	}
}

func TestGuardrails_ImplementPassesKeepRunningWhileTheTreeChanges(t *testing.T) {
	reviews := 0
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			reviews++
			return reviewSubmit("approve", fmt.Sprintf("Checked package in pass%d.go", reviews))
		}
		if err := os.WriteFile(filepath.Join(e.project, fmt.Sprintf("pass%d.go", reviews+1)), []byte("package retry\n"), 0o600); err != nil {
			t.Error(err)
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	for i := range 25 {
		allowedToolCall(t, e, "implement_worker", map[string]any{"prompt": "Implement the change"}, id)
		res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
		must(t, err)
		if res.IsError {
			t.Fatalf("implement pass %d = %+v", i+1, res)
		}
	}
	if st := e.readState(id); st.ImplementCalls != 25 || st.Stalled != "" {
		t.Fatalf("passes=%d stalled=%q, want 25 passes and no stall", st.ImplementCalls, st.Stalled)
	}
}

func TestGuardrails_TwoFailedPassesOnOneTreeStall(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	call := func() (*workflow.Block, map[string]any) {
		t.Helper()
		return e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "implement_worker", Input: map[string]any{"prompt": "Implement the plan"}})
	}
	dispatch := func() (adapter.ToolResult, error) {
		t.Helper()
		return e.execute("implement_worker", fmt.Sprintf(`{"prompt":"Implement the plan","runId":%q}`, id))
	}
	e.set(func() { e.llmStatus = 418; e.agyFailure = &adapter.Result{Code: 1, Stderr: "refused"} })
	for i := range 2 {
		if blk, _ := call(); blk != nil {
			t.Fatalf("implement call %d before the tree repeated = %+v", i+1, blk)
		}
		res, err := dispatch()
		if err == nil && !res.IsError {
			t.Fatalf("failed implement dispatch %d = %+v %v, want an error", i+1, res, err)
		}
	}
	st := e.readState(id)
	if st.ImplementCalls != 2 || st.Stalled != "the tree did not change" {
		t.Fatalf("passes=%d stalled=%q, want two passes stalled on the unchanged tree", st.ImplementCalls, st.Stalled)
	}
	want := fmt.Sprintf(workflow.ErrImplementCapFmt, st.Stalled)
	blk, mutated := call()
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("implement call after the repeated tree = %+v %v, want block %q", blk, mutated, want)
	}
}

func TestGuardrails_RepeatedFindingsStall(t *testing.T) {
	reviews := 0
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			reviews++
			return reviewSubmit("changes", fmt.Sprintf("cache.go:%d missing key", reviews))
		}
		if err := os.WriteFile(filepath.Join(e.project, fmt.Sprintf("pass%d.go", reviews+1)), []byte("package retry\n"), 0o600); err != nil {
			t.Error(err)
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	for i := range 2 {
		allowedToolCall(t, e, "implement_worker", map[string]any{"prompt": "Implement the change"}, id)
		res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
		must(t, err)
		if res.IsError {
			t.Fatalf("implement pass %d = %+v", i+1, res)
		}
	}
	st := e.readState(id)
	if st.Stalled != "the review repeated the same findings" {
		t.Fatalf("stalled=%q, want the repeated findings reason", st.Stalled)
	}
	want := fmt.Sprintf(workflow.ErrImplementCapFmt, st.Stalled)
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "implement_worker", Input: map[string]any{"prompt": "Implement the change"}})
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("implement call after the repeated findings = %+v %v, want block %q", blk, mutated, want)
	}
}

func TestGuardrails_ATreeRepeatedAfterAnotherStalls(t *testing.T) {
	findings := []string{"finding-alpha", "finding-beta", "finding-gamma"}
	reviews := 0
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			reviews++
			return reviewSubmit("changes", findings[reviews-1])
		}
		write := func(name string) {
			if err := os.WriteFile(filepath.Join(e.project, name), []byte("package retry\n"), 0o600); err != nil {
				t.Error(err)
			}
		}
		remove := func(name string) {
			if err := os.Remove(filepath.Join(e.project, name)); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
		}
		switch reviews {
		case 0:
			write("alpha.go")
		case 1:
			remove("alpha.go")
			write("beta.go")
		case 2:
			remove("beta.go")
			write("alpha.go")
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	for i := range 3 {
		allowedToolCall(t, e, "implement_worker", map[string]any{"prompt": "Implement the change"}, id)
		res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
		must(t, err)
		if res.IsError {
			t.Fatalf("implement pass %d = %+v", i+1, res)
		}
	}
	st := e.readState(id)
	if st.Stalled != "the tree did not change" {
		t.Fatalf("stalled=%q, want the repeated tree reason", st.Stalled)
	}
	want := fmt.Sprintf(workflow.ErrImplementCapFmt, st.Stalled)
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "implement_worker", Input: map[string]any{"prompt": "Implement the change"}})
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("implement call after the repeated tree = %+v %v, want block %q", blk, mutated, want)
	}
}

func TestGuardrails_TheSameApprovedCallRepeatedStalls(t *testing.T) {
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			return reviewSubmit("approve", "none")
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	for i := range 2 {
		allowedToolCall(t, e, "implement_worker", map[string]any{"prompt": "Implement the change"}, id)
		res, err := e.execute("implement_worker", `{"prompt":"Implement the change"}`)
		must(t, err)
		if res.IsError {
			t.Fatalf("implement pass %d = %+v", i+1, res)
		}
	}
	st := e.readState(id)
	if st.Stalled != "the same call repeated" {
		t.Fatalf("stalled=%q, want the repeated call reason", st.Stalled)
	}
	want := fmt.Sprintf(workflow.ErrImplementCapFmt, st.Stalled)
	blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "implement_worker", Input: map[string]any{"prompt": "Implement the change"}})
	if blk == nil || !blk.Block || blk.Reason != want || mutated != nil {
		t.Fatalf("implement call after the repeated call = %+v %v, want block %q", blk, mutated, want)
	}
}

// What a stage offers, its gate lets through: in Plan, skills, questions,
// steps, Git and searches of the whole project.
func TestWhatAStageOffersItsGateAllows(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StagePlan)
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
		if !slices.Contains(coding.StageTools(workflow.StagePlan), call.tool) && call.tool != "read" {
			t.Errorf("Plan does not offer %s", call.tool)
		}
		if block, _ := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: call.tool, Input: call.input}); block != nil {
			t.Errorf("Plan refuses %s: %s", call.tool, block.Reason)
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
	for range 2 {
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
	note := filepath.Join(e.store.RunDir(id), workflow.RedoNote(workflow.Stages[workflow.StageResearch]))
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
	for range 2 {
		e.advanceWithReceipt("advance")
		e.nextAuto()
		e.beginStage()
	}
	must(t, os.WriteFile(filepath.Join(e.project, "backoff.go"), []byte("package retry\n"), 0o600))
	output := e.store.StageOutput(id, workflow.StageExecute)
	must(t, e.store.WriteFile(filepath.Join(output, "implement.md"), []byte("## Changes\n- backoff.go: added the backoff.\n\n## Checks\n- pass\n"), 0o600))
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"plan","brief":"The backoff needs a cap the plan never chose"}`)
	must(t, err)
	note := e.readFile(filepath.Join(e.store.RunDir(id), workflow.RedoNote(workflow.Stages[workflow.StagePlan])))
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
	e.advanceTo(workflow.StagePlan)
	base := len(e.messages())

	e.fake.SetLastAssistantStop("error")
	for range 3 {
		e.settle()
	}
	if got := e.messages()[base:]; len(got) != 0 {
		t.Fatalf("a failed model must not be nudged: %+v", got)
	}
	e.expectNotify("warning", "The model stopped Plan with an error. Your next message continues the stage.")
	st := e.readState(id)
	if st.Stage != workflow.StagePlan || st.Outcome != "" || st.Recoveries != 0 || st.Escalated {
		t.Fatalf("a model error must leave Plan as it was: %+v", st)
	}

	e.fake.SetLastAssistantStop("stop")
	e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "switched to gemini, go on", Source: coding.SourceInteractive})
	e.handoff("# Plan", "advance")
	e.nextAuto()
	if st := e.readState(id); st.Stage != workflow.StageExecute {
		t.Fatalf("the next message must carry Plan on: %+v", st)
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
				if call := inspectPatch(request); call != "" {
					return call
				}
				seen = append(seen, e.reviewSaw(id, request))
				return testkit.LLMSubmit("## Verdict\napprove\n\n## Findings\nChecked the contents of cache.go.", "approve")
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

func isOverride(note, label, text string) bool {
	line := `^- \(` + label + `, attempt \d+, [^)]+\) ` + regexp.QuoteMeta(text) + `\n$`
	return regexp.MustCompile(line).MatchString(note)
}

func pendingReviewEnv(t *testing.T) (*env, string) {
	t.Helper()
	return pendingReviewEnvWithSetting(t, nil)
}

func pendingReviewEnvWithSetting(t *testing.T, setting func(string) string) (*env, string) {
	t.Helper()
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.3-flash"}
	e := newEnvWithModels(t, cfg)
	if setting != nil {
		e.engine = newTestEngine(e.t, e.fake, e.runner, llm.DefaultDoer(), coding.Config{
			AgentDir:  e.agentDir,
			AgentLoop: agentLoop(e.runner),
			Models:    e.withLLM(cfg).Now,
			Memory:    e.memory,
			Events:    e.captureEvent,
			Setting:   setting,
			Finish: func(f adapter.Finished) {
				e.mu.Lock()
				e.finished = append(e.finished, f)
				e.mu.Unlock()
			},
		})
	}
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	if err := os.WriteFile(filepath.Join(e.project, "cache.go"), []byte("package retry\nvar cache = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.receipt(id, "implement", e.store.ArtifactPath(id, workflow.StageExecute))
	_, err := e.store.WriteNote(id, "touched.txt", "cache.go\n")
	must(t, err)
	_, err = e.store.UpdateState(id, func(s *workflow.State) {
		s.ImplementCalls = 1
		s.PassReviewPending = fmt.Sprintf(coding.PassReviewChangesFmt, coding.ToolImplementWorkerName) + "\n## Findings\ncache.go:2 old-finding"
	})
	must(t, err)
	return e, id
}

func executeDoneHandoff(deviations string) string {
	return "## Changes\nAdded cache.go.\n\n## Checks\nRan focused tests.\n\n## Deviations\n" + deviations + "\n\n## Remaining risks\nNone.\n\n## Commits\n- feat: add cache | cache.go"
}

func TestOpenReviewFindingsStillBlockDoneWhilePassesRemain(t *testing.T) {
	e, id := pendingReviewEnv(t)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("None.")))
	must(t, err)
	if !res.IsError || !strings.Contains(res.Text, "old-finding") || len(e.llmRequests) != 0 {
		t.Fatalf("done handoff = %+v after %d reviews, want refusal with the open finding and no review", res, len(e.llmRequests))
	}
	if st := e.readState(id); st.PassReviewPending == "" {
		t.Fatalf("pending review was cleared: %+v", st)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); !os.IsNotExist(err) {
		t.Fatalf("refused handoff was saved: %v", err)
	}
}

func TestAnsweredDeviationsApproveClearsTheOpenReview(t *testing.T) {
	e, id := pendingReviewEnv(t)
	e.set(func() {
		e.llmScript = func(_ int, req map[string]any) string { return inspectPatch(req) }
		e.llmMarkdown = "## Verdict\napprove\n\n## Findings\nChecked the declaration in cache.go."
		e.llmOutcome = "approve"
	})
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: the finding is settled by the cache helper.")))
	must(t, err)
	if res.IsError || len(e.llmRequests) != 2 {
		t.Fatalf("done handoff = %+v after %d calls, want inspection then acceptance", res, len(e.llmRequests))
	}
	if !strings.Contains(fmt.Sprint(e.llmRequests), "old-finding") {
		t.Fatalf("reviewer requests = %v, want the open finding", e.llmRequests)
	}
	if st := e.readState(id); st.PassReviewPending != "" {
		t.Fatalf("pending review = %q, want cleared", st.PassReviewPending)
	}
	if saved := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute)); !strings.Contains(saved, "the finding is settled") {
		t.Fatalf("saved handoff = %q", saved)
	}
}

func TestANewChangesVerdictReplacesTheOpenReviewReport(t *testing.T) {
	e, id := pendingReviewEnv(t)
	e.set(func() {
		e.llmMarkdown = "## Verdict\nchanges\n\n## Findings\ncache.go:2 new-finding"
		e.llmOutcome = "changes"
	})
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: the finding is settled by the cache helper.")))
	must(t, err)
	if !res.IsError || !strings.Contains(res.Text, "new-finding") || strings.Contains(res.Text, "old-finding") {
		t.Fatalf("done handoff = %+v, want refusal with only the new finding", res)
	}
	st := e.readState(id)
	if !strings.Contains(st.PassReviewPending, "new-finding") || strings.Contains(st.PassReviewPending, "old-finding") || len(st.Trails["verify-tree"]) != 1 {
		t.Fatalf("state = pending %q verify tree trail %v, want the new finding replacing the old with one return", st.PassReviewPending, st.Trails["verify-tree"])
	}
}

func TestAnExhaustedImplementerRefusesDoneWithoutDeviations(t *testing.T) {
	e, id := pendingReviewEnv(t)
	_, err := e.store.UpdateState(id, func(s *workflow.State) { s.Stalled = "the tree did not change" })
	must(t, err)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("None.")))
	must(t, err)
	if !res.IsError || !strings.Contains(res.Text, "Deviations") || !strings.Contains(res.Text, "blocked") || strings.Contains(res.Text, coding.ToolImplementWorkerName) || !strings.Contains(res.Text, "old-finding") {
		t.Fatalf("done handoff = %+v, want a refusal naming Deviations and blocked, without implement_worker", res)
	}
	if len(e.llmRequests) != 0 {
		t.Fatalf("reviewer ran %d times, want none", len(e.llmRequests))
	}
}

func TestAnExhaustedImplementerRecordsOpenFindingsWithDeviations(t *testing.T) {
	e, id := pendingReviewEnv(t)
	_, err := e.store.UpdateState(id, func(s *workflow.State) { s.Stalled = "the tree did not change" })
	must(t, err)
	e.set(func() {
		e.llmMarkdown = "## Verdict\nchanges\n\n## Findings\ncache.go:2 open-finding"
		e.llmOutcome = "changes"
	})
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: the finding is settled by the cache helper.")))
	must(t, err)
	if res.IsError {
		t.Fatalf("done handoff = %+v, want acceptance with the open findings recorded", res)
	}
	if !strings.Contains(fmt.Sprint(e.llmRequests), "old-finding") {
		t.Fatalf("reviewer requests = %v, want the open pass finding", e.llmRequests)
	}
	saved := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
	if !strings.Contains(saved, "## Verification") || !strings.Contains(saved, "open-finding") {
		t.Fatalf("saved handoff = %q, want the open findings under Verification", saved)
	}
	if st := e.readState(id); st.PassReviewPending != "" {
		t.Fatalf("pending review = %q, want cleared", st.PassReviewPending)
	}
	if !slices.ContainsFunc(e.fake.Notifies, func(n testkit.NotifyCall) bool {
		return n.Level == "warning" && strings.Contains(n.Message, "found work left")
	}) {
		t.Fatalf("notifies = %+v, want a warning that the review found work left", e.fake.Notifies)
	}
}

func TestAnExhaustedImplementerKeepsOpenFindingsWhenVerificationCannotRun(t *testing.T) {
	e, id := pendingReviewEnv(t)
	_, err := e.store.UpdateState(id, func(s *workflow.State) { s.Stalled = "the tree did not change" })
	must(t, err)
	e.set(func() { e.llmStatus = 418 })
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: the finding is settled by the cache helper.")))
	must(t, err)
	if res.IsError {
		t.Fatalf("done handoff = %+v, want acceptance with the open findings recorded", res)
	}
	saved := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
	if !strings.Contains(saved, "## Verification") || !strings.Contains(saved, "old-finding") || !strings.Contains(saved, "Not verified:") {
		t.Fatalf("saved handoff = %q, want the prior findings and skipped verification under Verification", saved)
	}
	if st := e.readState(id); st.PassReviewPending != "" {
		t.Fatalf("pending review = %q, want cleared", st.PassReviewPending)
	}
	if !slices.ContainsFunc(e.fake.Notifies, func(n testkit.NotifyCall) bool {
		return n.Level == "warning" && strings.Contains(n.Message, "found work left")
	}) {
		t.Fatalf("notifies = %+v, want a warning that the review found work left", e.fake.Notifies)
	}
}

func TestAnExhaustedImplementerRefusesCombinedPendingWithoutImplementWorker(t *testing.T) {
	e, id := pendingReviewEnv(t)
	_, err := e.store.UpdateState(id, func(s *workflow.State) {
		s.Stalled = "the tree did not change"
		s.PassReviewPending = coding.PassReviewWaiting + "\nreviewer gave no verdict\n" +
			fmt.Sprintf(coding.PassReviewChangesFmt, coding.ToolImplementWorkerName) + "\n## Findings\ncache.go:2 old-finding"
	})
	must(t, err)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("None.")))
	must(t, err)
	if !res.IsError || !strings.Contains(res.Text, "old-finding") || strings.Contains(res.Text, coding.ToolImplementWorkerName) || strings.Contains(res.Text, coding.PassReviewWaiting) {
		t.Fatalf("done handoff = %+v, want a refusal with the prior finding, without the waiting notice or implement_worker", res)
	}
	if len(e.llmRequests) != 0 {
		t.Fatalf("reviewer ran %d times, want none", len(e.llmRequests))
	}
}

func TestAnsweredDeviationsWithIncompletePendingKeepBothFindingsAndIncomplete(t *testing.T) {
	e, id := pendingReviewEnvWithSetting(t, func(key string) string {
		if key == coding.VerifySetting {
			return "false"
		}
		return ""
	})
	_, err := e.store.UpdateState(id, func(s *workflow.State) {
		s.PassReviewPending = coding.PassReviewWaiting + "\nreviewer gave no verdict\n" +
			fmt.Sprintf(coding.PassReviewChangesFmt, coding.ToolImplementWorkerName) + "\n## Findings\ncache.go:2 old-finding"
	})
	must(t, err)
	before := len(e.fake.Notifies)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: the finding is settled by the cache helper.")))
	must(t, err)
	if res.IsError || len(e.llmRequests) != 0 {
		t.Fatalf("done handoff = %+v after %d reviews, want acceptance without a review", res, len(e.llmRequests))
	}
	saved := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
	if !strings.Contains(saved, "## Verification") || !strings.Contains(saved, "old-finding") || !strings.Contains(saved, "reviewer gave no verdict") {
		t.Fatalf("saved handoff = %q, want the open findings and incomplete review under Verification", saved)
	}
	if strings.Contains(saved, "Reviewer requested changes") {
		t.Fatalf("saved handoff = %q, want the incomplete reason without the changes header", saved)
	}
	if st := e.readState(id); st.PassReviewPending != "" {
		t.Fatalf("pending review = %q, want cleared", st.PassReviewPending)
	}
	incompleteWarn, openWarn := 0, 0
	for _, n := range e.fake.Notifies[before:] {
		if n.Level != "warning" {
			continue
		}
		if strings.Contains(n.Message, "did not complete") {
			incompleteWarn++
		}
		if strings.Contains(n.Message, "found work left") {
			openWarn++
		}
	}
	if incompleteWarn != 1 || openWarn != 1 {
		t.Fatalf("notifies = %+v, want one warning for the incomplete review and one for the open findings", e.fake.Notifies[before:])
	}
}

func TestAnExhaustedImplementerRecordsAnIncompletePassReview(t *testing.T) {
	e, id := pendingReviewEnv(t)
	_, err := e.store.UpdateState(id, func(s *workflow.State) {
		s.Stalled = "the tree did not change"
		s.PassReviewPending = coding.PassReviewWaiting + "\nreviewer unavailable"
	})
	must(t, err)
	e.set(func() { e.llmStatus = 418 })
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: the finding is settled by the cache helper.")))
	must(t, err)
	if res.IsError {
		t.Fatalf("done handoff = %+v, want acceptance with the incomplete review recorded", res)
	}
	saved := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
	if !strings.Contains(saved, "## Verification") || !strings.Contains(saved, "did not complete") || !strings.Contains(saved, "reviewer unavailable") || strings.Contains(saved, "found work left") {
		t.Fatalf("saved handoff = %q, want the incomplete pass review recorded without false findings", saved)
	}
	if st := e.readState(id); st.PassReviewPending != "" {
		t.Fatalf("pending review = %q, want cleared", st.PassReviewPending)
	}
	if slices.ContainsFunc(e.fake.Notifies, func(n testkit.NotifyCall) bool { return strings.Contains(n.Message, "found work left") }) {
		t.Fatalf("notifies = %+v, want no false review finding warning", e.fake.Notifies)
	}
	if !slices.ContainsFunc(e.fake.Notifies, func(n testkit.NotifyCall) bool {
		return n.Level == "warning" && strings.Contains(n.Message, "did not complete")
	}) {
		t.Fatalf("notifies = %+v, want a warning that the pass review did not complete", e.fake.Notifies)
	}
}

func TestAnIncompletePassReviewIsRecordedWithVerificationOff(t *testing.T) {
	e, id := pendingReviewEnvWithSetting(t, func(key string) string {
		if key == coding.VerifySetting {
			return "false"
		}
		return ""
	})
	_, err := e.store.UpdateState(id, func(s *workflow.State) {
		s.Stalled = "the tree did not change"
		s.PassReviewPending = coding.PassReviewWaiting + "\nreviewer unavailable"
	})
	must(t, err)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("None.")))
	must(t, err)
	if res.IsError || len(e.llmRequests) != 0 {
		t.Fatalf("done handoff = %+v after %d reviews, want acceptance without a review", res, len(e.llmRequests))
	}
	saved := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
	if !strings.Contains(saved, "## Verification") || !strings.Contains(saved, "did not complete") || !strings.Contains(saved, "reviewer unavailable") || strings.Contains(saved, "found work left") {
		t.Fatalf("saved handoff = %q, want the incomplete pass review recorded without false findings", saved)
	}
	if st := e.readState(id); st.PassReviewPending != "" {
		t.Fatalf("pending review = %q, want cleared", st.PassReviewPending)
	}
	if !slices.ContainsFunc(e.fake.Notifies, func(n testkit.NotifyCall) bool {
		return n.Level == "warning" && strings.Contains(n.Message, "did not complete")
	}) {
		t.Fatalf("notifies = %+v, want a warning that the pass review did not complete", e.fake.Notifies)
	}
}

func TestAnsweredDeviationsWithVerificationOffKeepFindingsInTheHandoff(t *testing.T) {
	e, id := pendingReviewEnvWithSetting(t, func(key string) string {
		if key == coding.VerifySetting {
			return "false"
		}
		return ""
	})
	before := len(e.fake.Notifies)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: the finding is settled by the cache helper.")))
	must(t, err)
	if res.IsError {
		t.Fatalf("done handoff = %+v, want acceptance with the open findings recorded", res)
	}
	if len(e.llmRequests) != 0 {
		t.Fatalf("reviewer ran %d times, want none with verification off", len(e.llmRequests))
	}
	saved := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
	if !strings.Contains(saved, "## Verification") || !strings.Contains(saved, "old-finding") {
		t.Fatalf("saved handoff = %q, want the prior findings under Verification", saved)
	}
	if st := e.readState(id); st.PassReviewPending != "" {
		t.Fatalf("pending review = %q, want cleared", st.PassReviewPending)
	}
	warnings := 0
	for _, n := range e.fake.Notifies[before:] {
		if n.Level != "warning" {
			continue
		}
		warnings++
		if !strings.Contains(n.Message, "found work left") {
			t.Fatalf("notifies = %+v, want the warning about the open findings", e.fake.Notifies[before:])
		}
	}
	if warnings != 1 {
		t.Fatalf("notifies = %+v, want exactly one warning", e.fake.Notifies[before:])
	}
}

func TestAnsweredPendingFindingsWithRepeatedReviewAreAcceptedWithTheReportRecorded(t *testing.T) {
	e, id := pendingReviewEnv(t)
	e.set(func() {
		e.llmMarkdown = "## Verdict\nchanges\n\n## Findings\ncache.go:2 open-finding"
		e.llmOutcome = "changes"
	})
	for round := 1; round <= 2; round++ {
		res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, executeDoneHandoff("cache.go: the finding is settled by the cache helper.")))
		must(t, err)
		if round == 1 {
			if !res.IsError {
				t.Fatalf("first done handoff = %+v, want a refusal", res)
			}
			continue
		}
		if res.IsError {
			t.Fatalf("repeated done handoff = %+v, want acceptance", res)
		}
	}
	if len(e.llmRequests) != 2 {
		t.Fatalf("reviews = %d, want two", len(e.llmRequests))
	}
	saved := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
	if !strings.Contains(saved, "## Verification") || !strings.Contains(saved, "open-finding") {
		t.Fatalf("saved handoff = %q, want the review report under Verification", saved)
	}
	if st := e.readState(id); st.PassReviewPending != "" {
		t.Fatalf("state = pending %q, want cleared pending", st.PassReviewPending)
	}
	if !slices.ContainsFunc(e.fake.Notifies, func(n testkit.NotifyCall) bool {
		return n.Level == "warning" && strings.Contains(n.Message, "still found work left")
	}) {
		t.Fatalf("notifies = %+v, want a warning that the review still found work left", e.fake.Notifies)
	}
}

// A model told that a review is pending goes on anyway, so the harness does
// the review that gave no verdict itself: before the next step, and at the
// handoff.
func TestAReviewWithoutAVerdictIsDoneAgainByTheHarness(t *testing.T) {
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.4"}
	e := newEnvWithModels(t, cfg)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	step, verdict, asked := "one", "changes", 0 // asked counts requests, of which a pass may take several
	var seen []string
	e.set(func() {
		e.llmScript = func(_ int, request map[string]any) string {
			if testkit.LLMStage(request) == "implement" {
				asked++
				if err := os.WriteFile(filepath.Join(e.project, step+".go"), []byte("package retry\n// "+step+"\n"), 0600); err != nil {
					t.Error(err)
				}
				return testkit.LLMSubmit("## Changes\nAdded "+step+".go.\n\n## Checks\nRan focused tests.", "done")
			}
			if call := inspectPatch(request); call != "" {
				return call
			}
			seen = append(seen, e.reviewSaw(id, request))
			return testkit.LLMSubmit("## Verdict\n"+verdict+"\n\n## Findings\nfinding-"+step+".go", verdict)
		}
	})
	_, err := e.execute("implement_worker", `{"prompt":"Implement step one"}`)
	must(t, err)
	if st := e.readState(id); st.PassReviewMissed != "Implement step one" || len(seen) != 0 {
		t.Fatalf("no reviewer could run: missed %q, %d reviews", st.PassReviewMissed, len(seen))
	}

	firstPass := asked
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.3-flash"}
	res, err := e.execute("implement_worker", `{"prompt":"Implement step two"}`)
	must(t, err)
	if !res.IsError || !strings.Contains(res.Text, "finding-one") || asked != firstPass {
		t.Fatalf("step two ran over an open review (%d requests, %d before): %s", asked, firstPass, res.Text)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "Implement step one") || !strings.Contains(seen[0], "+// one") {
		t.Fatalf("reviews saw %q", seen)
	}

	verdict = "approve"
	_, err = e.execute("implement_worker", `{"prompt":"Fix step one"}`)
	must(t, err)
	if st := e.readState(id); asked == firstPass || st.PassReviewMissed != "" || st.PassReviewPending != "" {
		t.Fatalf("after the fix: %d requests, %+v", asked, st)
	}

	_, err = e.store.UpdateState(id, func(s *workflow.State) {
		s.PassReviewMissed, s.PassReviewPending, s.PassReviewFiles = "Implement step one", coding.PassReviewWaiting, []string{"one.go"}
	})
	must(t, err)
	_, err = e.execute("workflow_handoff", `{"markdown":"done","outcome":"done"}`)
	must(t, err)
	if st := e.readState(id); st.PassReviewPending != "" || len(seen) < 3 {
		t.Fatalf("the handoff did not settle the review: %d reviews, %+v", len(seen), st)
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
			if call := inspectPatch(request); call != "" {
				return call
			}
			seen = append(seen, e.reviewSaw(id, request))
			return testkit.LLMSubmit("## Verdict\n"+verdict+"\n\n## Findings\nChecked package in "+step+".go", verdict)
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
			if call := inspectPatch(request); call != "" {
				return call
			}
			seen = append(seen, e.reviewSaw(id, request))
			return testkit.LLMSubmit("## Verdict\n"+verdict+"\n\n## Findings\n"+findings+" in "+step+".go", verdict)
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

func TestGuardrails_ExecuteNeedsGit(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCwd(t.TempDir())
	err := e.engine.Start(e.ctx, adapter.Brief{Task: startPrompt, Entry: "execute", Context: "the plan it relies on"})
	expectError(t, err, coding.ErrNoGitHead)
	if runs := e.runIDs(); len(runs) != 0 {
		t.Fatalf("runs = %v, want none", runs)
	}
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
		{entry: "design", stage: workflow.StagePlan, prior: prior, context: "Keep the public API.", wantSeed: "## Findings\nSplit the scheduler.\n\nKeep the public API."},
		{entry: "Plan", stage: workflow.StagePlan, context: "Use a clock interface.", wantSeed: "Use a clock interface."},
		{entry: "design", wantErrFmt: coding.NeedsContextFmt},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			e := newEnv(t)
			e.fake.SetIdle(true)
			err := e.engine.Start(e.ctx, adapter.Brief{Task: startPrompt, Entry: tc.entry, Context: tc.context, Prior: tc.prior})
			if tc.wantErrFmt != "" {
				expectError(t, err, fmt.Sprintf(tc.wantErrFmt, "Plan"))
				return
			}
			must(t, err)
			id := e.runID()
			if marker := e.marker(); marker.ID != id || marker.Stage != tc.stage {
				t.Fatalf("marker = %+v, want stage %d", marker, tc.stage)
			}
			if tc.wantSeed != "" {
				if got := e.readFile(e.store.ArtifactPath(id, workflow.StageResearch)); got != tc.wantSeed+"\n" {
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
		if got := string(e.finished[0].Value); got != `{"remaining":[]}` {
			t.Fatalf("finished value = %s; want the remaining list the handoff gives, empty here", got)
		}
	})
	t.Run("the value and the checks of the latest check run", func(t *testing.T) {
		t.Setenv("GOFLAGS", "")
		t.Setenv("GOENV", "off")
		testkit.RequireGit(t)
		e := newEnv(t)
		initGoProject(t, e.project)
		id := executeDone(t, e)
		if res, err := e.execute("workflow_check", `{"scope":"all"}`); err != nil || res.IsError {
			t.Fatalf("workflow_check = %+v, %v", res, err)
		}
		handoff := e.handoffWithCommits("- retry the push", "- test: retry the push | retry_test.go")
		if handoff.IsError {
			t.Fatalf("handoff = %+v", handoff)
		}
		e.nextAuto()
		if len(e.finished) != 1 || e.finished[0].RunID != id {
			t.Fatalf("finished = %+v", e.finished)
		}
		if got := string(e.finished[0].Value); got != `{"remaining":["retry the push"]}` {
			t.Fatalf("finished value = %s; want the remaining risk as a list", got)
		}
		if got := e.finished[0].Checks; len(got) != 3 || got[2].Command != "go test -p="+strconv.Itoa(projectcheck.ParallelJobs())+" -json -count=1 ./..." || !got[2].Passed {
			t.Fatalf("finished checks = %+v; want the build, vet and test runs of the latest check, the test run passing", got)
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
		e.advanceTo(workflow.StagePlan)
		if len(e.finished) != 0 {
			t.Fatalf("a run that goes on must not hand back: %+v", e.finished)
		}
	})
}

func TestEscalatedStageRebindsWithoutDispatch(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	for range 3 {
		e.settle()
	}
	before := len(e.messages())
	e.fake.SetSessionID("replacement")
	if e.engine.OnResume(e.ctx, adapter.ResumeEvent{Interrupted: true}) {
		t.Fatal("resumed a paused turn")
	}
	e.settle()
	if st := e.readState(id); st.SessionID != "replacement" || !st.Escalated || len(e.messages()) != before {
		t.Fatalf("state after replacement = %+v", st)
	}
	e.engine.OnInput(e.ctx, adapter.InputEvent{Text: "continue", Source: coding.SourceInteractive})
	if st := e.readState(id); st.Escalated {
		t.Fatalf("operator could not continue: %+v", st)
	}
}
