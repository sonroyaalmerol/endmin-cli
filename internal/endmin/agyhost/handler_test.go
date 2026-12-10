package agyhost_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agyhost"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
)

func TestStartOpensResearchStage(t *testing.T) {
	f := newFixture(t)
	host, h := f.start()
	f.expectActive(host, "read", "bash", "edit", "write", "workflow_start", "workflow_control", "workflow_handoff", "agy_worker", "implement_worker")
	id := f.startResearch(h)
	root := f.store.RunDir(id)
	f.expectFile(filepath.Join(root, "task.md"), startPrompt+"\n")
	f.expectFile(filepath.Join(root, "cwd.txt"), f.repo)
	if _, err := f.store.Stat(filepath.Join(root, "prior.md")); !os.IsNotExist(err) {
		t.Fatalf("no prior.md expected for a first run: %v", err)
	}
	st := f.state(id)
	if st.Stage != workflow.StageResearch || st.SessionID != host.SessionID() || st.Completed || st.Paused || st.Recoveries != 0 || st.Outcome != "" {
		t.Fatalf("state after start = %+v", st)
	}
	saved := f.saved(host)
	if saved.SessionID != st.SessionID || saved.Cwd != f.repo || len(saved.SessionID) != 16 {
		t.Fatalf("session file = %+v", saved)
	}
	if got := entries(saved, workflow.MarkerType); len(got) != 1 || got[0] != fmt.Sprintf(`{"id":%q,"stage":0,"primary":{"provider":"antigravity","id":"gemini"}}`, id) {
		t.Fatalf("marker entries = %s", got)
	}
	if got := entries(saved, workflow.StageStartedType); len(got) != 1 || got[0] != fmt.Sprintf(`{"id":%q,"stage":0}`, id) {
		t.Fatalf("started entries = %s", got)
	}
	if !slices.Equal(saved.Active, []string{"read", "agy_worker", "workflow_handoff", "workflow_control"}) {
		t.Fatalf("saved active tools = %q", saved.Active)
	}
	f.expectActive(host, "read", "agy_worker", "workflow_handoff", "workflow_control")
	f.expectStatus(host, "Endmin "+id+": Research")
	path := host.SessionPath()
	if want := filepath.Join(f.stateDir, "sessions"); filepath.Dir(path) != want {
		t.Fatalf("session path = %s, want it under %s", path, want)
	}
	info, err := os.Stat(path)
	must(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("session file mode = %v, want 0600", info.Mode().Perm())
	}
	info, err = os.Stat(filepath.Dir(path))
	must(t, err)
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("sessions dir mode = %v, want 0700", info.Mode().Perm())
	}
	if f.log.String() != "" {
		t.Fatalf("a clean start must not log: %q", f.log.String())
	}
	text, isError := f.call(h, "workflow_start", `{"task":"Another"}`)
	if !isError || text != workflow.ErrPreExecuteToolBlocked {
		t.Fatalf("workflow_start during a stage = %q (%v)", text, isError)
	}
	if runs := f.runIDs(); len(runs) != 1 {
		t.Fatalf("runs = %v", runs)
	}
}

func (f *fixture) runIDs() []string {
	f.t.Helper()
	runs, err := f.store.ReadDir(f.store.RunsDir())
	must(f.t, err)
	out := make([]string, 0, len(runs))
	for _, run := range runs {
		out = append(out, run.Name())
	}
	slices.Sort(out)
	return out
}

func (f *fixture) newRun(before []string) string {
	f.t.Helper()
	for _, id := range f.runIDs() {
		if !slices.Contains(before, id) {
			return id
		}
	}
	f.t.Fatalf("no new run after %v", before)
	return ""
}

func entries(st savedSession, customType string) []string {
	var out []string
	for _, entry := range st.Entries {
		if entry.Type == customType {
			out = append(out, string(entry.Data))
		}
	}
	return out
}

func TestHandoffAdvanceStartsDesign(t *testing.T) {
	f := newFixture(t)
	host, h := f.start()
	id := f.startResearch(h)
	researchSession := host.SessionID()
	text, isError := f.call(h, "workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"advance"}`, handoffDoc(workflow.StageResearch, "# Findings")))
	if !isError || text != workflow.ErrResearchNeedsDiscover {
		t.Fatalf("handoff without discovery = %q (%v)", text, isError)
	}
	f.discover(host, id)
	text, isError = f.call(h, "workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"advance"}`, handoffDoc(workflow.StageResearch, "# Findings")))
	want := fmt.Sprintf(`Handoff saved: %s. Stop now; endmin-cli applies outcome "advance" automatically when this turn settles.`, f.store.ArtifactPath(id, 0)) + instructionsSep + f.kickoff(id, workflow.StageDesign)
	if isError || text != want {
		t.Fatalf("handoff = %q (%v)\nwant %q", text, isError, want)
	}
	f.expectFile(f.store.ArtifactPath(id, 0), handoffDoc(workflow.StageResearch, "# Findings")+"\n")
	st := f.state(id)
	if st.Stage != workflow.StageDesign || st.SessionID != host.SessionID() || st.SessionID == researchSession || st.Outcome != "" || st.Jump != nil || st.Recoveries != 0 {
		t.Fatalf("state after advance = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "workflow-locks", id+".advance.lock")); !os.IsNotExist(err) {
		t.Fatalf("advance.lock must be released: %v", err)
	}
	saved := f.saved(host)
	if got := entries(saved, workflow.MarkerType); len(got) != 1 || got[0] != fmt.Sprintf(`{"id":%q,"stage":1,"primary":{"provider":"antigravity","id":"gemini"}}`, id) {
		t.Fatalf("marker entries after advance = %s", got)
	}
	if got := entries(saved, workflow.WorkerReceiptType); len(got) != 0 {
		t.Fatalf("receipts belong to the stage session and must not survive the rotation = %s", got)
	}
	if got := entries(saved, workflow.StageStartedType); len(got) != 1 || got[0] != fmt.Sprintf(`{"id":%q,"stage":1}`, id) {
		t.Fatalf("started entries after advance = %s", got)
	}
	f.expectActive(host, "read", "workflow_handoff", "workflow_control")
	f.expectStatus(host, "Endmin "+id+": Design")

	text, isError = f.call(h, "workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"advance"}`, handoffDoc(workflow.StageDesign, "# Design")))
	want = fmt.Sprintf(`Handoff saved: %s. Stop now; endmin-cli applies outcome "advance" automatically when this turn settles.`, f.store.ArtifactPath(id, 1)) + instructionsSep + f.kickoff(id, workflow.StagePlan)
	if isError || text != want {
		t.Fatalf("second advance = %q (%v)\nwant %q", text, isError, want)
	}
	if st := f.state(id); st.Stage != workflow.StagePlan {
		t.Fatalf("state after second advance = %+v", st)
	}
	f.expectStatus(host, "Endmin "+id+": Plan")
}

func TestSessionStateSurvivesRestart(t *testing.T) {
	f := newFixture(t)
	first, _ := f.start()
	id := f.startResearch(f.newHandler(first))
	f.discover(first, id)
	sessionID := first.SessionID()

	second, h := f.host(f.repo)
	if second.SessionID() != sessionID {
		t.Fatalf("session id changed across restart: %s -> %s", sessionID, second.SessionID())
	}
	f.expectActive(second, "read", "agy_worker", "workflow_handoff", "workflow_control")
	f.expectStatus(second, "Endmin "+id+": Research")
	if got := second.CustomEntries(workflow.WorkerReceiptType); len(got) != 1 {
		t.Fatalf("receipts after restart = %s", got)
	}

	hook, err := agyhost.NewEngine(f.ctx, f.options(f.repo))
	must(t, err)
	count, err := hook.BumpNudge(sessionID)
	must(t, err)
	if count != 1 {
		t.Fatalf("nudge count = %d", count)
	}
	if got := f.saved(second).Nudges[sessionID]; got != 1 {
		t.Fatalf("nudges on disk = %v", f.saved(second).Nudges)
	}

	text, isError := f.call(h, "workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"advance"}`, handoffDoc(workflow.StageResearch, "# Findings")))
	want := fmt.Sprintf(`Handoff saved: %s. Stop now; endmin-cli applies outcome "advance" automatically when this turn settles.`, f.store.ArtifactPath(id, 0)) + instructionsSep + f.kickoff(id, workflow.StageDesign)
	if isError || text != want {
		t.Fatalf("handoff after restart = %q (%v)\nwant %q", text, isError, want)
	}
	saved := f.saved(second)
	if saved.Nudges[sessionID] != 1 || saved.SessionID == sessionID {
		t.Fatalf("a later save must keep the hook's nudge count and rotate the session: %+v", saved)
	}
	if got := entries(saved, workflow.MarkerType); len(got) != 1 || !strings.Contains(got[0], `"stage":1`) {
		t.Fatalf("marker entries = %s", got)
	}
}

func (f *fixture) newHandler(host *agyhost.Host) *agyhost.Handler {
	return agyhost.NewHandler(host, host.Engine)
}

func TestHandoffDoneCompletesRun(t *testing.T) {
	f := newFixture(t)
	host, h := f.start()
	id := f.startResearch(h)
	f.discover(host, id)
	text, isError := f.call(h, "workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, handoffDoc(workflow.StageResearch, "# Audit only")))
	path := f.store.ArtifactPath(id, 0)
	want := fmt.Sprintf(`Handoff saved: %s. Stop now; endmin-cli applies outcome "done" automatically when this turn settles.`, path) + "\n\n" + agyhost.NoticesHeading + "\n- [info] " + fmt.Sprintf(engine.NotifyCompleteFmt, path)
	if isError || text != want {
		t.Fatalf("done handoff = %q (%v)\nwant %q", text, isError, want)
	}
	st := f.state(id)
	if !st.Completed || st.Cancelled || st.Escalated || st.Stage != workflow.StageResearch {
		t.Fatalf("state after done = %+v", st)
	}
	f.expectStatus(host, "Endmin "+id+": complete")
	if !strings.Contains(f.log.String(), "endmin: info: "+fmt.Sprintf(engine.NotifyCompleteFmt, path)+"\n") {
		t.Fatalf("log = %q, want the completion notice on stderr", f.log.String())
	}
	text, isError = f.call(h, "workflow_control", `{"action":"pause"}`)
	if !isError || text != engine.ErrNoActiveStage {
		t.Fatalf("control after completion = %q (%v)", text, isError)
	}
	text, isError = f.call(h, "workflow_start", fmt.Sprintf(`{"task":%q}`, "Fix the remaining flaky test"))
	if isError || !strings.Contains(text, "Endmin Research (run-") || !strings.Contains(text, "This continues an earlier run; its findings are in ") {
		t.Fatalf("follow-up start = %q (%v)", text, isError)
	}
	runs := f.runIDs()
	if len(runs) != 2 {
		t.Fatalf("runs = %v, want the completed run and the follow-up", runs)
	}
	next := runs[0]
	if next == id {
		next = runs[1]
	}
	f.expectFile(filepath.Join(f.store.RunDir(next), "prior.md"), handoffDoc(workflow.StageResearch, "# Audit only")+"\n")
	f.expectFile(filepath.Join(f.store.RunDir(next), "task.md"), "Fix the remaining flaky test\n"+fmt.Sprintf(workflow.FollowUpNoteFmt, id))
	f.expectStatus(host, "Endmin "+next+": Research")
	f.expectActive(host, "read", "agy_worker", "workflow_handoff", "workflow_control")
}

func TestControlJumpStartsTargetStage(t *testing.T) {
	f := newFixture(t)
	host, h := f.start()
	id := f.startResearch(h)
	text, isError := f.call(h, "implement_worker", `{"prompt":"Apply the plan"}`)
	if !isError || text != workflow.ErrImplementWorkerStage {
		t.Fatalf("implement_worker before Execute = %q (%v)", text, isError)
	}
	text, isError = f.call(h, "workflow_control", `{"action":"jump","stage":"execute"}`)
	if !isError || text != workflow.JumpNeedsBriefText(workflow.StageExecute) {
		t.Fatalf("jump without brief = %q (%v)", text, isError)
	}
	text, isError = f.call(h, "workflow_control", `{"action":"jump","stage":"execute","brief":"Findings: use approach B"}`)
	want := "Switching to Execute when this turn settles. Stop now.\n\n" + agyhost.NoticesHeading + "\n- [info] Switching to Execute as requested." + instructionsSep + f.kickoff(id, workflow.StageExecute)
	if isError || text != want {
		t.Fatalf("jump = %q (%v)\nwant %q", text, isError, want)
	}
	f.expectFile(f.store.ArtifactPath(id, 2), "Findings: use approach B\n")
	st := f.state(id)
	if st.Stage != workflow.StageExecute || st.Jump != nil || st.Paused || st.Outcome != "" {
		t.Fatalf("state after jump = %+v", st)
	}
	f.expectStatus(host, "Endmin "+id+": Execute")
	f.expectActive(host, "read", "agy_worker", "workflow_handoff", "workflow_control", "implement_worker")
	saved := f.saved(host)
	if got := entries(saved, workflow.MarkerType); len(got) != 1 || !strings.Contains(got[0], `"stage":3`) {
		t.Fatalf("marker entries = %s", got)
	}
	if !slices.Equal(saved.Active, []string{"read", "agy_worker", "workflow_handoff", "workflow_control", "implement_worker"}) {
		t.Fatalf("saved active tools = %q", saved.Active)
	}

	text, isError = f.call(h, "workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, handoffDoc(workflow.StageExecute, "# Executed")))
	if !isError || text != workflow.ErrExecuteNeedsImplement {
		t.Fatalf("execute handoff without implement receipt = %q (%v)", text, isError)
	}
	res, err := h.Call(f.ctx, "implement_worker", json.RawMessage(`{"prompt":"Apply the plan","note":"keep"}`), nil)
	must(t, err)
	if !res.IsError || !strings.Contains(res.Text, "model") {
		t.Fatalf("implement_worker without an available model must report an error result: %+v", res)
	}

	text, isError = f.call(h, "workflow_control", `{"action":"pause"}`)
	if isError || text != fmt.Sprintf(engine.ReplyPausingFmt, "Execute") {
		t.Fatalf("pause = %q (%v)", text, isError)
	}
	if !f.state(id).Paused {
		t.Fatalf("pause must persist")
	}
	text, isError = f.call(h, "workflow_control", `{"action":"resume"}`)
	if isError || text != engine.ReplyResumed {
		t.Fatalf("resume = %q (%v)", text, isError)
	}
	text, isError = f.call(h, "workflow_control", `{"action":"stop"}`)
	if isError || text != engine.ReplyStopped {
		t.Fatalf("stop = %q (%v)", text, isError)
	}
	if st := f.state(id); !st.Completed || !st.Cancelled {
		t.Fatalf("state after stop = %+v", st)
	}
	f.expectStatus(host, "Endmin "+id+": closed; chat freely")
	f.expectActive(host, "read", "bash", "edit", "write", "workflow_start", "agy_worker", "implement_worker")
	if block, rewritten := host.Engine.OnToolCall(f.ctx, engine.ToolCallEvent{ToolName: "bash", Input: map[string]any{"command": "ls"}}); block != nil || rewritten != nil {
		t.Fatalf("gating must stop once the stage is closed: %+v %v", block, rewritten)
	}
}

type fakeExecutor struct {
	desc      engine.Description
	block     *workflow.Block
	rewritten map[string]any
	result    engine.ToolResult
	err       error
	calls     []string
	params    []string
	settle    func()
	onExecute func()
	onCommand func()
	fail      error
	commands  []string
	starts    int
}

func (e *fakeExecutor) Describe() engine.Description { return e.desc }

func (e *fakeExecutor) OnSessionStart(context.Context) { e.starts++ }

func (e *fakeExecutor) OnToolCall(context.Context, engine.ToolCallEvent) (*workflow.Block, map[string]any) {
	return e.block, e.rewritten
}

func (e *fakeExecutor) Execute(_ context.Context, tool, callID string, params json.RawMessage, onUpdate engine.Update) (engine.ToolResult, error) {
	e.calls = append(e.calls, tool+"("+callID+")")
	e.params = append(e.params, string(params))
	if e.onExecute != nil {
		e.onExecute()
	}
	if onUpdate != nil {
		onUpdate("progress 1")
	}
	return e.result, e.err
}

func (e *fakeExecutor) OnAgentSettled(context.Context, engine.SettledEvent) {
	if e.settle != nil {
		e.settle()
	}
}

func (e *fakeExecutor) RunCommand(_ context.Context, name, args string) error {
	e.commands = append(e.commands, strings.TrimSpace(name+" "+args))
	if e.onCommand != nil {
		e.onCommand()
	}
	return e.fail
}

func TestHandlerListsEngineTools(t *testing.T) {
	models := modelconfig.Config{}
	desc := engine.Describe(models)
	f := newFixture(t)
	host, _ := f.start()
	h := agyhost.NewHandler(host, &fakeExecutor{desc: desc})
	tools := h.Tools()
	if len(tools) != 9 {
		t.Fatalf("tools = %+v", tools)
	}
	want := map[string]string{
		"workflow_start":            workflow.ToolWorkflowStartDesc,
		"workflow_control":          workflow.ToolWorkflowControlDesc,
		"workflow_handoff":          workflow.ToolWorkflowHandoffDesc,
		"agy_worker":                worker.AgyWorkerDescription(models) + "\n\n" + worker.ToolAgyWorkerSnippet + "\n\nGuidelines:\n- " + worker.ToolAgyWorkerGuidelines + "\n- " + worker.ToolAgyWorkerGuideline2,
		"implement_worker":          worker.ToolImplementWorkerDescription + "\n\n" + worker.ToolImplementWorkerSnippet,
		"workflow_read":             engine.ToolWorkflowReadDesc,
		"workflow_ls":               engine.ToolWorkflowLsDesc,
		"workflow_grep":             engine.ToolWorkflowGrepDesc,
		"workflow_knowledge_search": engine.ToolWorkflowKnowledgeSearchDesc,
	}
	for i, spec := range desc.Tools {
		if tools[i].Name != spec.Name || tools[i].Description != want[spec.Name] || string(tools[i].InputSchema) != string(spec.Parameters) {
			t.Fatalf("tool %d = %+v\nwant description %q and schema %s", i, tools[i], want[spec.Name], spec.Parameters)
		}
	}
	tools[0].Name = "changed"
	if h.Tools()[0].Name != "workflow_start" {
		t.Fatalf("Tools must return a copy")
	}
	var _ mcp.Handler = h
}

func TestHandlerCallGateRewriteAndErrors(t *testing.T) {
	f := newFixture(t)
	host, _ := f.start()
	ex := &fakeExecutor{desc: engine.Describe(modelconfig.Config{}), block: &workflow.Block{Block: true, Reason: "not here"}}
	h := agyhost.NewHandler(host, ex)
	progress := []string{}
	res, err := h.Call(f.ctx, "workflow_start", nil, func(text string) { progress = append(progress, text) })
	must(t, err)
	if !res.IsError || res.Text != "not here" || len(ex.calls) != 0 {
		t.Fatalf("blocked call = %+v calls = %v", res, ex.calls)
	}
	_, err = h.Call(f.ctx, "bash", json.RawMessage(`{"command":"ls"}`), nil)
	if err == nil || err.Error() != `unknown tool "bash"` {
		t.Fatalf("unknown tool err = %v", err)
	}
	res, err = h.Call(f.ctx, "workflow_start", json.RawMessage(`[1]`), nil)
	must(t, err)
	if !res.IsError || !strings.HasPrefix(res.Text, "invalid arguments: ") {
		t.Fatalf("invalid args = %+v", res)
	}

	ex.block = nil
	ex.rewritten = map[string]any{"prompt": "x", "runId": "run-abc123", "note": float64(1)}
	ex.result = engine.ToolResult{Text: "plain result", Details: map[string]any{"k": "v"}}
	res, err = h.Call(f.ctx, "agy_worker", json.RawMessage(`{"prompt":"x","note":1}`), func(text string) { progress = append(progress, text) })
	must(t, err)
	if res.IsError || res.Text != "plain result" {
		t.Fatalf("plain call = %+v", res)
	}
	if len(ex.calls) != 1 || !strings.HasPrefix(ex.calls[0], "agy_worker(") || len(ex.calls[0]) != len("agy_worker(")+16+len(")") {
		t.Fatalf("execute calls = %v, want a 16-hex call id", ex.calls)
	}
	if len(ex.params) != 1 || ex.params[0] != `{"note":1,"prompt":"x","runId":"run-abc123"}` {
		t.Fatalf("execute params = %q, want the rewritten input", ex.params)
	}
	if !slices.Equal(progress, []string{"progress 1"}) {
		t.Fatalf("progress = %q", progress)
	}
	ex.rewritten = nil
	ex.params = nil
	_, err = h.Call(f.ctx, "workflow_start", json.RawMessage(`{"task":"x"}`), nil)
	must(t, err)
	if ex.params[0] != `{"task":"x"}` {
		t.Fatalf("untouched params = %q", ex.params)
	}

	ex.err = errors.New("boom")
	res, err = h.Call(f.ctx, "workflow_start", json.RawMessage(`{}`), nil)
	must(t, err)
	if !res.IsError || res.Text != "boom" {
		t.Fatalf("engine error = %+v", res)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	_, err = h.Call(ctx, "workflow_start", json.RawMessage(`{}`), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled call must surface its error, got %v", err)
	}
	ex.err = nil
	ex.result = engine.ToolResult{Text: "flagged", IsError: true}
	res, err = h.Call(f.ctx, "workflow_start", json.RawMessage(`{}`), nil)
	must(t, err)
	if !res.IsError || res.Text != "flagged" {
		t.Fatalf("isError result = %+v", res)
	}
}

func TestHandlerDrainsAfterTerminate(t *testing.T) {
	f := newFixture(t)
	host, _ := f.start()
	ex := &fakeExecutor{desc: engine.Describe(modelconfig.Config{}), result: engine.ToolResult{Text: "Switching now.", Terminate: true}}
	ex.settle = func() {
		host.SendUserMessage("/workflow-next --auto", ports.SendOpts{ExpandTemplates: true})
		host.Notify(ports.LevelInfo, "Switching to Design as requested.")
		host.SendUserMessage("Endmin Design (run-abc123). Read this stage contract.", ports.SendOpts{})
	}
	h := agyhost.NewHandler(host, ex)
	res, err := h.Call(f.ctx, "workflow_control", json.RawMessage(`{"action":"jump","stage":"design","brief":"x"}`), nil)
	must(t, err)
	want := "Switching now.\n\n" + agyhost.NoticesHeading + "\n- [info] Switching to Design as requested." + instructionsSep + "Endmin Design (run-abc123). Read this stage contract."
	if res.IsError || res.Text != want {
		t.Fatalf("drained result = %q\nwant %q", res.Text, want)
	}
	if !slices.Equal(ex.commands, []string{"workflow-next --auto"}) {
		t.Fatalf("commands = %q", ex.commands)
	}
	if host.Pending() != 0 || len(host.TakeNotices()) != 0 {
		t.Fatalf("the drain must empty the outbox and the notices")
	}

	ex.settle = func() {
		host.SendUserMessage("Finish the stage.", ports.SendOpts{})
	}
	ex.result = engine.ToolResult{Text: "Paused.", Terminate: false}
	host.SendUserMessage("queued before the call", ports.SendOpts{})
	res, err = h.Call(f.ctx, "workflow_control", json.RawMessage(`{"action":"resume"}`), nil)
	must(t, err)
	if want := "Paused." + instructionsSep + "queued before the call\n\nFinish the stage."; res.Text != want {
		t.Fatalf("drain with a pending outbox = %q\nwant %q", res.Text, want)
	}

	ex.settle = nil
	ex.onExecute = func() { host.Notify(ports.LevelWarning, "Could not start stage: nope") }
	ex.result = engine.ToolResult{Text: "Resumed."}
	res, err = h.Call(f.ctx, "workflow_control", json.RawMessage(`{"action":"resume"}`), nil)
	must(t, err)
	if want := "Resumed.\n\n" + agyhost.NoticesHeading + "\n- [warning] Could not start stage: nope"; res.Text != want {
		t.Fatalf("notices without a drain = %q\nwant %q", res.Text, want)
	}
	if host.Pending() != 0 {
		t.Fatalf("a call without Terminate must not drain the outbox")
	}
}
