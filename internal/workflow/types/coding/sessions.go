package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/rules"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

func (e *Engine) presetFor(cur *specpkg.Current) specpkg.Preset {
	if cur == nil {
		return e.cfg.ModelConfig().PresetFor("", "")
	}
	return e.cfg.ModelConfig().PresetFor(cur.Provider, cur.ID)
}

func (e *Engine) currentPreset() specpkg.Preset { return e.presetFor(e.host.Current()) }

func (e *Engine) stagePreset(marker specpkg.Marker) specpkg.Preset {
	if marker.Primary != nil {
		return e.presetFor(marker.Primary)
	}
	return e.currentPreset()
}

// kickoffExtra is the preset's stage notes plus a pointer to the persistent
// memory the session already carries in its system prompt. The pointer is one
// line: the block itself must not be duplicated into every stage kickoff.
func (e *Engine) kickoffExtra(cur *specpkg.Current) []string {
	extra := slices.Clone(e.presetFor(cur).KickoffExtra)
	if line := e.memoryKickoffLine(); line != "" {
		extra = append(extra, line)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.overNote != "" {
		extra = append(extra, e.overNote)
	}
	return extra
}

// memoryKickoffLine summarizes the curated rules of both scopes for the kickoff.
func (e *Engine) memoryKickoffLine() string {
	store := e.cfg.Memory
	if store == nil {
		return ""
	}
	snap, err := store.Snapshot()
	if err != nil {
		return ""
	}
	rules := slices.Concat(snap.UserRules, snap.RepoRules)
	if len(rules) == 0 {
		return ""
	}
	names := make([]string, 0, 4)
	for _, rule := range rules {
		if len(names) == 4 {
			break
		}
		names = append(names, rule.Name)
	}
	return fmt.Sprintf(workflow.KickoffMemoryFmt, len(rules), strings.Join(names, ", "))
}

func (e *Engine) OnSessionStart(ctx context.Context) {
	e.resetRuntimeState()
	e.syncSession()
}

func (e *Engine) OnSessionReplaced(ctx context.Context, previous string) {
	if marker, ok := workflow.StageMarker(e.host); ok && previous != "" {
		saved, err := e.store.ReadState(marker.ID)
		if err == nil && !saved.Completed && saved.Stage == marker.Stage && saved.SessionID == previous {
			if err := e.rebindSession(marker.ID); err != nil {
				e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
			}
		}
	}
	e.syncSession()
}

func (e *Engine) resetRuntimeState() {
	e.mu.Lock()
	e.queued = nil
	e.handoffReady = ""
	e.handoffRejects = map[string]int{}
	e.baseTools = nil
	e.adhoc = nil
	e.mu.Unlock()
	e.discover.ClearAwaiting()
	e.discover.ClearSkipped()
	e.impl.ClearSkipped()
	e.scopeMu.Lock()
	e.scopeTurns = nil
	e.scopeMu.Unlock()
}

func (e *Engine) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*workflow.Block, map[string]any) {
	marker, gated := e.gatedMarker()
	if !gated {
		return e.adhocGate(ev), nil
	}
	if reason := e.nativeVirtual(ev); reason != "" {
		return &workflow.Block{Block: true, Reason: reason}, nil
	}
	if block := e.fast.Block(ctx, marker, ev.ToolName, ev.Input); block != nil {
		return block, nil
	}
	if block := e.scopeTurnBlock(ctx, marker, ev); block != nil {
		return block, nil
	}
	return e.decide(ctx, marker, ev)
}

func writesDesign(input map[string]any) bool {
	action, ok := input["action"].(string)
	return !ok || design.Writes(action)
}

func (e *Engine) adhocGate(ev adapter.ToolCallEvent) *workflow.Block {
	if ev.ToolName != "edit" && ev.ToolName != "write" {
		return nil
	}
	if _, _, done := e.completedRun(); !done {
		return nil
	}
	path, ok := ev.Input["path"].(string)
	if !ok || path == "" {
		return nil
	}
	target := workflow.ResolveInput(e.host.Cwd(), strings.TrimPrefix(path, "@"))
	if target == "" {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.adhoc == nil {
		e.adhoc = map[string]struct{}{}
	}
	if _, seen := e.adhoc[target]; seen {
		return nil
	}
	if len(e.adhoc) >= adhocFileBudget {
		return &workflow.Block{Block: true, Reason: workflow.ErrAdhocBudget}
	}
	e.adhoc[target] = struct{}{}
	return nil
}

func cloneInput(input map[string]any) map[string]any {
	out := make(map[string]any, len(input)+1)
	maps.Copy(out, input)
	return out
}

func (e *Engine) nativeVirtual(ev adapter.ToolCallEvent) string {
	switch ev.ToolName {
	case "read", "ls", "grep", "find", "edit", "write":
	default:
		return ""
	}
	path, ok := ev.Input["path"].(string)
	if !ok {
		return ""
	}
	return e.nativeVirtualProblem(path)
}

func (e *Engine) reserveScoutCall(id string) string {
	failCapped := false
	counted := false
	if _, err := e.store.UpdateState(id, func(s *workflow.State) {
		if s.ScoutFailures >= workflow.MaxScoutFailures {
			failCapped = true
			return
		}
		if s.ScoutCalls >= workflow.MaxScoutCalls {
			return
		}
		s.ScoutCalls++
		counted = true
	}); err != nil {
		return ""
	}
	if failCapped {
		return fmt.Sprintf(workflow.ErrScoutFailCapFmt, workflow.MaxScoutFailures)
	}
	if !counted {
		return fmt.Sprintf(workflow.ErrScoutCapFmt, workflow.MaxScoutCalls)
	}
	return ""
}

func (e *Engine) recordScoutFailure(id string) {
	marker, live := e.liveMarker()
	if !live || marker.Stage != workflow.StageResearch || marker.ID != id {
		return
	}
	_, err := e.store.UpdateState(id, func(s *workflow.State) {
		if s.ScoutCalls > 0 {
			s.ScoutCalls--
		}
		s.ScoutFailures++
	})
	if err != nil {
		return
	}
}

func (e *Engine) reserveImplementCall(id string) string {
	if e.reservePass(id, func(s *workflow.State) *int {
		if s.ImplementFailures >= workflow.MaxImplementFailures {
			return nil
		}
		return &s.ImplementCalls
	}, workflow.MaxImplementCalls) {
		return fmt.Sprintf(workflow.ErrImplementCapFmt, workflow.MaxImplementCalls, workflow.MaxImplementFailures)
	}
	return ""
}

func (e *Engine) reserveRefineCall(id string) string {
	if e.reservePass(id, func(s *workflow.State) *int {
		if s.ImplementFailures >= workflow.MaxImplementFailures {
			return nil
		}
		return &s.RefineCalls
	}, workflow.MaxRefineCalls) {
		return fmt.Sprintf(workflow.ErrRefineCapFmt, workflow.MaxRefineCalls)
	}
	return ""
}

// reservePass takes one worker pass from the counter count picks, unless the
// counter is at limit or count returns nil, and reports whether it was capped.
func (e *Engine) reservePass(id string, count func(*workflow.State) *int, limit int) bool {
	capped := false
	if _, err := e.store.UpdateState(id, func(s *workflow.State) {
		n := count(s)
		if n == nil || *n >= limit {
			capped = true
			return
		}
		*n++
	}); err != nil {
		return false
	}
	return capped
}

// recordImplementResult updates the failure streak of the live Execute stage
// and reports how many passes it has used.
// runTransition is where a saved handoff goes. Execute blocked because no
// implementation model could run goes to the user: a recovery pass would
// design the same change again and block on the same models.
func runTransition(stage int, saved workflow.State, override bool) workflow.Transition {
	step := workflow.PlanTransition(stage, saved.Outcome, saved.Recoveries, override)
	if step.Kind == workflow.TransitionRecover && stage == workflow.StageExecute && saved.NoImplementer && !override {
		return workflow.Transition{Kind: workflow.TransitionEscalate}
	}
	return step
}

func (e *Engine) recordImplementResult(id string, res adapter.ToolResult, callErr error) (int, bool) {
	marker, live := e.liveMarker()
	if !live || marker.Stage != workflow.StageExecute || marker.ID != id {
		return 0, false
	}
	st, err := e.store.UpdateState(id, func(s *workflow.State) {
		s.NoImplementer = callErr == nil && res.Details[DetailNoModel] == true
		if callErr != nil || res.IsError {
			s.ImplementFailures++
			return
		}
		s.ImplementFailures = 0
	})
	if err != nil {
		return 0, false
	}
	return st.ImplementCalls, true
}

func bindStageWorker(marker specpkg.Marker, input map[string]any) (*workflow.Block, map[string]any) {
	var params workflow.WorkerParams
	if _, present := input["stage"]; present {
		stage, _ := input["stage"].(string)
		params.Stage = &stage
	}
	if _, present := input["runId"]; present {
		runID, _ := input["runId"].(string)
		params.RunID = &runID
	}
	if model, ok := input["model"].(string); ok {
		params.Model = &model
	}
	if _, present := input["reviewPaths"]; present {
		paths := []string{}
		if list, ok := input["reviewPaths"].([]any); ok {
			for _, item := range list {
				if path, ok := item.(string); ok {
					paths = append(paths, path)
				}
			}
		}
		params.ReviewPaths = paths
	}
	if block := workflow.BindStageWorker(marker, &params); block != nil {
		return block, nil
	}
	out := cloneInput(input)
	if params.RunID == nil {
		delete(out, "runId")
	} else {
		out["runId"] = *params.RunID
	}
	if params.Stage != nil {
		out["stage"] = *params.Stage
	}
	return nil, out
}

func (e *Engine) OnInput(ctx context.Context, ev adapter.InputEvent) adapter.InputResult {
	if ev.Source != SourceExtension {
		e.discover.ClearAwaiting()
		e.mu.Lock()
		e.adhoc = nil
		e.mu.Unlock()
	}
	return e.onInputSessions(ctx, ev)
}

func (e *Engine) onInputSessions(ctx context.Context, ev adapter.InputEvent) adapter.InputResult {
	host := e.host
	if marker, live := e.syncSession(); live {
		if res, ok := e.beginOnInput(marker, ev); ok {
			return res
		}
		e.resumeOnInput(marker, ev)
		return adapter.InputResult{}
	}
	if e.closedMarkerBlocksRouting() {
		return adapter.InputResult{}
	}
	if ev.Source == SourceExtension || ev.HasImages || e.hasQueued() || !host.IsIdle() || len(ev.Text) > workflow.HandoffBytes {
		return adapter.InputResult{}
	}
	task := e.routeInput(ev.Text)
	if task == nil {
		return adapter.InputResult{}
	}
	task.SessionID = host.SessionID()
	e.emitTransition(true, workflow.Stages[task.Stage].Label)
	e.setQueued(task)
	if task.Stage == workflow.StageDesign {
		e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(workflow.NotifyContinueRunFmt, task.Earlier))
	} else {
		e.host.Notify(specpkg.LevelInfo, workflow.NotifyAutoStartResearch)
	}
	return adapter.InputResult{Action: adapter.InputHandled, SendAfter: dispatchSpec()}
}

// routeInput is the run an operator message starts, or nil when the session
// answers it. After a finished run a follow-up builds on that run: a Research
// that ended the run goes on to Design when the message approves its findings
// or points at them, since researching again would only find them again; any
// other follow-up that points back starts Research with that run's last
// handoff.
func (e *Engine) routeInput(text string) *queuedTask {
	verbs := e.currentPreset().IntentVerbs
	fresh := workflow.ShouldStartWorkflowWith(text, verbs)
	id, saved, done := e.completedRun()
	if !done {
		if !fresh {
			return nil
		}
		return &queuedTask{Task: text}
	}
	starts := fresh || workflow.ShouldStartFollowUpWith(text, verbs)
	refers := workflow.RefersBack(text)
	if saved.Stage == workflow.StageResearch && saved.Outcome == workflow.OutcomeDone && ((starts && refers) || workflow.IsGoAhead(text)) {
		if task := e.continueResearch(id, text); task != nil {
			return task
		}
	}
	if !starts {
		return nil
	}
	task := &queuedTask{Task: text}
	if refers || !fresh {
		task.Earlier = id
	}
	return task
}

// continueResearch takes a Research that ended its run on to Design.
func (e *Engine) continueResearch(id, text string) *queuedTask {
	_, findings, err := e.store.ReadHandoff(id, workflow.StageResearch)
	if err != nil {
		return nil
	}
	prior, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "task.md"))
	if err != nil {
		return nil
	}
	task := fmt.Sprintf(workflow.ContinueTaskFmt, strings.TrimSpace(text), id, strings.TrimSpace(string(prior)))
	return &queuedTask{Task: task, Stage: workflow.StageDesign, Context: &findings, Earlier: id}
}

// lastHandoff is the handoff a finished run ended on.
func (e *Engine) lastHandoff(id string) (string, bool) {
	saved, err := e.store.ReadState(id)
	if err != nil || !workflow.ValidStage(saved.Stage) {
		return "", false
	}
	for stage := saved.Stage; stage >= 0; stage-- {
		if _, markdown, err := e.store.ReadHandoff(id, stage); err == nil {
			return markdown, true
		}
	}
	return "", false
}

func dispatchSpec() *specpkg.SendSpec {
	return &specpkg.SendSpec{Text: DispatchWorkflow, Opts: specpkg.SendOpts{ExpandTemplates: true}}
}

func (e *Engine) OnAgentSettled(ctx context.Context, ev adapter.SettledEvent) {
	e.fast.WindowSettle(ctx)
	e.onSettledSessions(ctx, ev.Aborted)
}

func (e *Engine) onSettledSessions(ctx context.Context, aborted bool) {
	host := e.host
	if aborted && e.hasQueued() {
		e.setQueued(nil)
		e.endTransition()
		host.Notify(specpkg.LevelWarning, workflow.NotifyTurnInterrupted)
		return
	}
	if e.hasQueued() {
		host.SendUserMessage(DispatchWorkflow, specpkg.SendOpts{ExpandTemplates: true})
		return
	}
	marker, ok := workflow.StageMarker(host)
	if !ok {
		return
	}
	session := host.SessionID()
	if e.takeHandoffReady(session) {
		if aborted {
			e.endTransition()
			host.Notify(specpkg.LevelWarning, workflow.NotifyTurnInterrupted)
			return
		}
		e.fast.MarkSent(marker.ID)
		host.SendUserMessage(NextAuto, specpkg.SendOpts{ExpandTemplates: true})
		return
	}
	if aborted {
		return
	}
	saved, err := e.store.AssertActive(marker, session)
	if err != nil {
		return
	}
	if saved.Outcome != "" {
		e.advanceSaved(marker, saved)
		return
	}
	switch host.LastAssistantStop() {
	case StopReasonError:
		e.endTransition()
		host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyModelStoppedFmt, workflow.Stages[marker.Stage].Label))
		return
	case StopReasonAborted:
		return
	}
	if saved.FastTripped && saved.Jump != nil {
		if saved.FastSent {
			return
		}
		if !workflow.ValidStage(*saved.Jump) {
			e.endTransition()
			return
		}
		e.emitTransition(true, workflow.Stages[*saved.Jump].Label)
		host.SendUserMessage(NextAuto, specpkg.SendOpts{ExpandTemplates: true})
		return
	}
	e.emitTransition(true, workflow.Stages[marker.Stage].Label)
	e.repairMissingHandoff(ctx, host, marker, saved)
}

// advanceSaved moves on from a stage whose outcome is saved but whose
// transition never ran, as after an interrupted turn or an escalation: the
// operator's next turn is what resumes it. A pause holds until that turn
// lifts it.
func (e *Engine) advanceSaved(marker specpkg.Marker, saved workflow.State) {
	if saved.Paused {
		return
	}
	next := NextAuto
	if saved.Escalated {
		next = NextOperator
	}
	e.emitTransition(true, transitionLabel(marker.Stage, saved))
	e.host.SendUserMessage(next, specpkg.SendOpts{ExpandTemplates: true})
}

// beginOnInput starts a stage that waited for a model once there is one: the
// message is kept as guidance, which the kickoff carries, so it starts the
// stage rather than reaching a session that has no task yet.
func (e *Engine) beginOnInput(marker specpkg.Marker, ev adapter.InputEvent) (adapter.InputResult, bool) {
	text := strings.TrimSpace(ev.Text)
	if !operatorText(ev, text) || len(e.host.CustomEntries(workflow.StageStartedType)) > 0 || e.host.Current() == nil {
		return adapter.InputResult{}, false
	}
	if _, err := e.store.AppendNote(marker.ID, workflow.OverridesNote, fmt.Sprintf(OverrideNoteFmt, workflow.Stages[marker.Stage].Label, text)); err != nil {
		e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
		return adapter.InputResult{}, false
	}
	return adapter.InputResult{Action: adapter.InputHandled, SendAfter: &specpkg.SendSpec{Text: BeginStage, Opts: specpkg.SendOpts{ExpandTemplates: true}}}, true
}

func operatorText(ev adapter.InputEvent, text string) bool {
	return ev.Source != SourceExtension && text != "" && !strings.HasPrefix(text, "/")
}

// resumeOnInput lifts an escalation, or a pause that took hold, when the
// operator writes to a stopped stage; a pause still waiting for its stage to
// end stays. The message is kept as guidance for every later stage, since
// the run goes on in fresh sessions that would not see it.
func (e *Engine) resumeOnInput(marker specpkg.Marker, ev adapter.InputEvent) {
	text := strings.TrimSpace(ev.Text)
	if !operatorText(ev, text) {
		return
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil || !(saved.Escalated || (saved.Paused && saved.Outcome != "")) {
		return
	}
	if _, err := e.store.AppendNote(marker.ID, workflow.OverridesNote, fmt.Sprintf(OverrideNoteFmt, workflow.Stages[marker.Stage].Label, text)); err != nil {
		e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
		return
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Paused = false
		if st.Outcome == "" {
			st.Escalated = false
		}
	}); err != nil {
		e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
	}
}

// gatedMarker is the stage whose rules a call follows: that of the session's
// run until the run is over, also when another session took it over.
func (e *Engine) gatedMarker() (specpkg.Marker, bool) {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return marker, false
	}
	saved, err := e.store.ReadState(marker.ID)
	return marker, err == nil && !saved.Completed
}

func (e *Engine) liveMarker() (specpkg.Marker, bool) {
	host := e.host
	marker, ok := workflow.StageMarker(host)
	if !ok {
		return specpkg.Marker{}, false
	}
	if _, err := e.store.AssertActive(marker, host.SessionID()); err != nil {
		return marker, false
	}
	return marker, true
}

func (e *Engine) syncSession() (specpkg.Marker, bool) {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		e.captureBaseTools()
		return specpkg.Marker{}, false
	}
	if live, ok := e.liveMarker(); ok {
		e.activateStage(live)
		return live, true
	}
	e.releaseStage(marker)
	return specpkg.Marker{}, false
}

func (e *Engine) captureBaseTools() {
	e.mu.Lock()
	captured := e.baseTools != nil
	e.mu.Unlock()
	if captured {
		return
	}
	active := e.host.Active()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.baseTools == nil {
		e.baseTools = active
	}
}

func (e *Engine) releaseStage(marker specpkg.Marker) {
	host := e.host
	host.SetStatus(workflow.StatusKey, workflow.StatusClosed(marker.ID))
	available := host.All()
	e.mu.Lock()
	base := e.baseTools
	e.mu.Unlock()
	if base == nil {
		base = available
	}
	next := uniqueTools(append(slices.Clone(base), ToolWorkflowStart))
	next = slices.DeleteFunc(next, func(name string) bool {
		return name == ToolWorkflowHandoff || name == ToolWorkflowControl || !slices.Contains(available, name)
	})
	if !toolsEqual(next, host.Active()) {
		host.SetActive(next)
	}
}

func (e *Engine) activateStage(marker specpkg.Marker) {
	host := e.host
	host.SetStatus(workflow.StatusKey, workflow.StatusStage(marker.ID, marker.Stage))
	active := host.Active()
	wanted := StageTools(marker.Stage)
	if marker.Stage == workflow.StageExecute {
		e.mu.Lock()
		base := e.baseTools
		e.mu.Unlock()
		if base == nil {
			base = host.All()
		}
		wanted = uniqueTools(append(slices.DeleteFunc(slices.Clone(base), func(name string) bool { return name == ToolWorkflowStart }), wanted...))
	}
	available := host.All()
	next := uniqueTools(wanted)
	next = slices.DeleteFunc(next, func(name string) bool { return !slices.Contains(available, name) })
	if !toolsEqual(next, active) {
		host.SetActive(next)
	}
}

func uniqueTools(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := names[:0]
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func toolsEqual(next, active []string) bool {
	if len(next) != len(active) {
		return false
	}
	return !slices.ContainsFunc(next, func(name string) bool { return !slices.Contains(active, name) })
}

func (e *Engine) closedMarkerBlocksRouting() bool {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return false
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		return true
	}
	return saved.Cancelled || saved.Escalated || !saved.Completed
}

// completedRun is the run this session finished, when it ended on its own:
// a stopped or escalated run is not one to build on.
func (e *Engine) completedRun() (string, workflow.State, bool) {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return "", workflow.State{}, false
	}
	if _, live := e.liveMarker(); live {
		return "", workflow.State{}, false
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		return "", workflow.State{}, false
	}
	return marker.ID, saved, saved.Completed && !saved.Cancelled && !saved.Escalated
}

func (e *Engine) startStage(ctx context.Context, marker specpkg.Marker, carry workflow.State) (bool, error) {
	if marker.Stage == workflow.StageExecute {
		// What the run changes is told from this. A failure leaves no note,
		// so the implementer's first pass tries again.
		if err := e.beginRun(ctx, marker.ID); err != nil {
			e.host.Notify(specpkg.LevelWarning, strings.TrimSpace(fmt.Sprintf(baselineFailedFmt, err)))
		}
	}
	primary := e.host.Current()
	if primary != nil && primary.ID == "" {
		// A run resumed without a session has no model yet to inherit: the
		// stage session picks one as any first session does.
		primary = nil
	}
	data, err := json.Marshal(specpkg.Marker{ID: marker.ID, Stage: marker.Stage, Primary: primary})
	if err != nil {
		return false, err
	}
	spec := specpkg.NewSessionSpec{
		Entries: []specpkg.Entry{{Type: workflow.MarkerType, Data: data}},
		Setup: func(sessionID string) error {
			attempt, err := e.nextAttempt(marker.ID)
			if err != nil {
				return err
			}
			return e.store.SaveState(marker.ID, workflow.State{
				SessionID:        sessionID,
				Stage:            marker.Stage,
				Attempt:          attempt,
				Paused:           carry.Paused,
				Recoveries:       carry.Recoveries,
				Fast:             carry.Fast,
				FastYellowTokens: carry.FastYellowTokens,
				FastRedTokens:    carry.FastRedTokens,
				FastYellowTurns:  carry.FastYellowTurns,
				FastRedTurns:     carry.FastRedTurns,
				FastTuneSamples:  carry.FastTuneSamples,
				NoFast:           carry.NoFast,
			})
		},
		Send: &specpkg.SendSpec{Text: BeginCommand, Opts: specpkg.SendOpts{ExpandTemplates: true}},
	}
	cancelled, err := e.host.NewSession(ctx, spec)
	if err != nil || cancelled {
		// No new stage session means no turn to take over the loading indicator.
		e.endTransition()
	}
	return cancelled, err
}

func (e *Engine) nextAttempt(id string) (int, error) {
	saved, err := e.store.ReadState(id)
	if err != nil {
		if os.IsNotExist(err) {
			return 1, nil
		}
		return 0, err
	}
	return saved.Attempt + 1, nil
}

func (e *Engine) cmdWorkflow(ctx context.Context, args string) error {
	host := e.host
	mine := e.queuedFor(host.SessionID())
	entry := 0
	var deferred, earlier string
	var context *string
	if mine != nil {
		deferred = mine.Task
		entry = mine.Stage
		context = mine.Context
		earlier = mine.Earlier
	}
	e.clearQueued()
	task := strings.TrimSpace(args)
	if task == "" {
		task = deferred
	}
	if task == "" {
		host.Notify(specpkg.LevelWarning, workflow.NotifyUsageWorkflow)
		return nil
	}
	if _, live := e.liveMarker(); live {
		host.Notify(specpkg.LevelWarning, workflow.NotifyStageStillRunning)
		return nil
	}
	seed := task
	if context != nil {
		seed = *context
	}
	var prior string
	if earlier != "" {
		prior, _ = e.lastHandoff(earlier)
	}
	return e.openRun(ctx, task, entry, seed, prior)
}

// openRun creates a run for task and opens its entry stage. seed is what a
// later entry builds on; prior is the last handoff of a finished run that a
// Research entry reads beside the task.
func (e *Engine) openRun(ctx context.Context, task string, entry int, seed, prior string) error {
	host := e.host
	if err := host.WaitForIdle(ctx); err != nil {
		return err
	}
	e.emitTransition(true, workflow.Stages[entry].Label)
	id, root, err := e.store.CreateRun(workflow.CreateRunOpts{Cwd: host.Cwd(), Task: task, Context: seed, Stage: entry})
	if err == nil && entry > 0 {
		err = e.storeBrief(root, seed)
	}
	if err == nil && entry == workflow.StageResearch && strings.TrimSpace(prior) != "" {
		_, err = e.store.AppendNote(id, workflow.EarlierRunNote, prior)
	}
	if err != nil {
		e.endTransition()
		return err
	}
	cancelled, err := e.startStage(ctx, specpkg.Marker{ID: id, Stage: entry}, workflow.State{})
	if err != nil {
		return err
	}
	if cancelled {
		host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyNotStartedFmt, workflow.Stages[entry].Label, root))
	}
	return nil
}

// Start opens a run for brief at its entry stage. A later entry builds on the
// prior run's report and what the conversation settled; Research reads the
// prior report beside the task.
func (e *Engine) Start(ctx context.Context, brief adapter.Brief) error {
	task := strings.TrimSpace(brief.Task)
	if task == "" {
		return errors.New(ErrTaskInvalid)
	}
	entry := 0
	if brief.Entry != "" {
		idx, ok := workflow.StageIndex(workflow.NormalizeEnum(brief.Entry, true))
		if !ok {
			return fmt.Errorf(ErrInvalidStageFmt, brief.Entry)
		}
		entry = idx
	}
	if _, live := e.liveMarker(); live {
		return errors.New(ErrStageAlreadyActive)
	}
	var prior string
	if brief.Prior != nil {
		prior = strings.TrimSpace(brief.Prior.Report)
	}
	seed := task
	if entry > 0 {
		seed = strings.TrimSpace(strings.Join([]string{prior, strings.TrimSpace(brief.Context)}, "\n\n"))
		if seed == "" {
			return fmt.Errorf(NeedsContextFmt, workflow.Stages[entry].Label)
		}
	}
	if entry == workflow.StageExecute && !e.inGit(ctx, e.host.Cwd()) {
		return errors.New(ErrNoGitHead)
	}
	if entry > 0 {
		prior = ""
	}
	return e.openRun(ctx, task, entry, seed, prior)
}

// finish hands the run back once it is over, with its last handoff as the
// report.
func (e *Engine) finish(id string, outcome adapter.Outcome) {
	if e.cfg.Finish == nil {
		return
	}
	report, _ := e.lastHandoff(id)
	e.cfg.Finish(adapter.Finished{Workflow: Name, RunID: id, Outcome: outcome, Report: report})
}

func (e *Engine) cmdWorkflowBegin(ctx context.Context, args string) error {
	host := e.host
	marker, ok := workflow.StageMarker(host)
	if !ok {
		return nil
	}
	sent := false
	err := func() error {
		if _, err := e.store.AssertActive(marker, host.SessionID()); err != nil {
			return err
		}
		if len(host.CustomEntries(workflow.StageStartedType)) > 0 {
			return nil
		}
		if strings.TrimSpace(args) == BeginInherit && marker.Primary != nil {
			primary := marker.Primary
			cur := host.Current()
			if cur == nil || cur.Provider != primary.Provider || cur.ID != primary.ID {
				model, found := host.Find(primary.Provider, primary.ID)
				if !found || !host.SetModel(model) {
					host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyInheritFailedFmt, primary.Provider, primary.ID))
					return nil
				}
			}
			if primary.Thinking != "" {
				host.SetThinking(primary.Thinking)
			}
		}
		current := host.Current()
		if current == nil {
			host.Notify(specpkg.LevelWarning, workflow.NotifyNoPrimaryModel)
			return nil
		}
		host.AppendEntry(workflow.StageStartedType, map[string]any{"id": marker.ID, "stage": marker.Stage})
		kickoff, err := e.store.Kickoff(marker.ID, marker.Stage, append(e.kickoffExtra(current), e.frontendAdvice(marker)...))
		if err != nil {
			return err
		}
		host.SendUserMessage(kickoff, specpkg.SendOpts{})
		sent = true
		return nil
	}()
	if err != nil {
		host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCouldNotStartFmt, err))
	}
	if !sent {
		// No kickoff means no new turn to carry the loading indicator.
		e.endTransition()
	}
	return nil
}

func (e *Engine) cmdWorkflowNext(ctx context.Context, args string) error {
	host := e.host
	marker, ok := workflow.StageMarker(host)
	if !ok {
		e.host.Notify(specpkg.LevelWarning, workflow.NotifyNoStageInSession)
		return nil
	}
	e.transition(ctx, marker, strings.TrimSpace(args) == "--auto")
	return nil
}

func (e *Engine) transition(ctx context.Context, marker specpkg.Marker, auto bool) {
	host := e.host
	e.announceTransition(marker)
	err := e.transitionLocked(ctx, marker, auto)
	if err != nil {
		e.endTransition()
		host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
	}
}

// transitionState reads the saved state for the label only, so a transition
// announcement can name the stage it is moving toward before the work starts.
func (e *Engine) transitionState(marker specpkg.Marker) workflow.State {
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		return workflow.State{Stage: marker.Stage}
	}
	return saved
}

// announceTransition opens the handover gap for a stage marker so a front end
// keeps its loading indicator alive until the next turn starts.
func (e *Engine) announceTransition(marker specpkg.Marker) {
	e.emitTransition(true, transitionLabel(marker.Stage, e.transitionState(marker)))
}

func (e *Engine) transitionLocked(ctx context.Context, marker specpkg.Marker, auto bool) (err error) {
	host := e.host
	if err := host.WaitForIdle(ctx); err != nil {
		return err
	}
	release, err := e.store.AcquireAdvanceLock(marker.ID)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	if _, err := e.store.AssertActive(marker, host.SessionID()); err != nil {
		return err
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		return err
	}
	if saved.Jump != nil && workflow.ValidStage(*saved.Jump) {
		host.Notify(specpkg.LevelInfo, fmt.Sprintf(NotifySwitchingFmt, workflow.Stages[*saved.Jump].Label))
		_, err := e.startStage(ctx, specpkg.Marker{ID: marker.ID, Stage: *saved.Jump}, workflow.State{Paused: false, Recoveries: saved.Recoveries, NoFast: saved.NoFast || saved.FastTripped})
		return err
	}
	if saved.Outcome == "" {
		return errors.New(workflow.ErrNoSavedHandoff)
	}
	if auto && saved.Paused {
		e.endTransition()
		host.SetStatus(workflow.StatusKey, workflow.StatusPausedAfter(marker.ID, marker.Stage))
		host.Notify(specpkg.LevelInfo, fmt.Sprintf(NotifyPausedFmt, workflow.Stages[marker.Stage].Label))
		return nil
	}
	run := e.run(marker.ID)
	output, err := run.Load(stageID(marker.Stage))
	if err != nil {
		return e.reopenStage(marker, err)
	}
	verdict, reason := e.judge(ctx, marker, saved, output)
	e.emit(EventVerdict, VerdictData{
		Stage:   stageName(marker.Stage),
		Verdict: string(verdict),
		Reason:  reason,
	})
	switch verdict {
	case specpkg.VerdictHalt:
		e.endTransition()
		return e.haltWorkflow(marker, reason)
	case specpkg.VerdictRevise:
		if saved.Revises < specpkg.ReviseCap {
			return e.reviseStage(marker, reason)
		}
	case specpkg.VerdictRecover:
		recovered, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Outcome = workflow.OutcomeBlocked })
		if err != nil {
			return err
		}
		saved = recovered
	}
	if _, err := run.Advance(stageID(marker.Stage), specpkg.VerdictAccept); err != nil {
		return e.reopenStage(marker, err)
	}
	if err := e.store.ClearRedo(marker.ID, marker.Stage); err != nil {
		return err
	}
	path, _, err := e.store.ReadHandoff(marker.ID, marker.Stage)
	if err != nil {
		return err
	}
	recoveries := saved.Recoveries
	step := runTransition(marker.Stage, saved, !auto && saved.Escalated)
	switch step.Kind {
	case workflow.TransitionFinish:
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Completed = true; st.Escalated = false }); err != nil {
			return err
		}
		e.endTransition()
		host.SetStatus(workflow.StatusKey, workflow.StatusComplete(marker.ID))
		host.Notify(specpkg.LevelInfo, fmt.Sprintf(NotifyCompleteFmt, path))
		if marker.Stage == workflow.StageExecute && saved.Outcome == workflow.OutcomeDone {
			e.commitRun(ctx, marker)
		}
		e.finish(marker.ID, adapter.OutcomeDone)
		return nil
	case workflow.TransitionEscalate:
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Escalated = true }); err != nil {
			return err
		}
		e.endTransition()
		host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		if saved.NoImplementer {
			host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyNoImplementerFmt, path))
		} else {
			host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyEscalatedFmt, workflow.MaxRecoveries, path))
		}
		return nil
	case workflow.TransitionRecover:
		if _, err := e.store.CopyRecovery(marker.ID, recoveries+1, path); err != nil {
			return err
		}
		host.Notify(specpkg.LevelInfo, fmt.Sprintf(NotifyRecoveryFmt, workflow.Stages[marker.Stage].Label, recoveries+1))
		_, err := e.startStage(ctx, specpkg.Marker{ID: marker.ID, Stage: workflow.StageResearch}, workflow.State{Paused: saved.Paused, Recoveries: recoveries + 1, NoFast: saved.NoFast || (saved.Fast && saved.FastTripped)})
		return err
	default:
		carry := workflow.State{Paused: saved.Paused, Recoveries: recoveries}
		if marker.Stage == workflow.StageResearch && saved.Outcome == workflow.OutcomeFast && step.Stage == workflow.StageExecute {
			if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, workflow.StagePlan), []byte(strings.TrimSpace(output.Markdown)+"\n"), 0o600); err != nil {
				return err
			}
			carry.Fast = true
			if tuned, samples := e.fast.TunedConfig(); samples > 0 {
				carry.FastYellowTokens = int64(tuned.YellowTokens)
				carry.FastRedTokens = int64(tuned.RedTokens)
				carry.FastYellowTurns = tuned.YellowTurns
				carry.FastRedTurns = tuned.RedTurns
				carry.FastTuneSamples = samples
			}
			e.fast.CaptureBaseline(ctx, marker.ID)
		}
		_, err := e.startStage(ctx, specpkg.Marker{ID: marker.ID, Stage: step.Stage}, carry)
		return err
	}
}

type startParams struct {
	Task    string  `json:"task"`
	Stage   *string `json:"stage"`
	Context *string `json:"context"`
}

func (e *Engine) workflowStart(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	var p startParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return adapter.ToolResult{}, err
	}
	host := e.host
	if _, live := e.liveMarker(); live {
		return adapter.ToolResult{}, errors.New(ErrStageAlreadyActive)
	}
	if e.hasQueued() {
		return adapter.ToolResult{}, errors.New(ErrWorkflowQueued)
	}
	brief := strings.TrimSpace(p.Task)
	if brief == "" {
		return adapter.ToolResult{}, errors.New(ErrTaskInvalid)
	}
	entry := 0
	if p.Stage != nil && *p.Stage != "" {
		idx, ok := workflow.StageIndex(workflow.NormalizeEnum(*p.Stage, e.currentPreset().LenientArgs))
		if !ok {
			return adapter.ToolResult{}, fmt.Errorf(ErrInvalidStageFmt, *p.Stage)
		}
		entry = idx
	}
	var context *string
	if p.Context != nil {
		trimmed := strings.TrimSpace(*p.Context)
		context = &trimmed
	}
	if entry > 0 && (context == nil || *context == "") {
		return adapter.ToolResult{}, fmt.Errorf(NeedsContextFmt, workflow.Stages[entry].Label)
	}
	text := fmt.Sprintf(OpeningSessionFmt, workflow.Stages[entry].Label)
	if !e.inGit(ctx, host.Cwd()) {
		if entry == workflow.StageExecute {
			return adapter.ToolResult{}, errors.New(ErrNoGitHead)
		}
		text += "\n\n" + NoteExecuteNeedsGit
	}
	if len(brief) > workflow.HandoffBytes {
		text += "\n\n" + fmt.Sprintf(NoteTaskLongFmt, len(brief), workflow.HandoffBytes)
	}
	e.emitTransition(true, workflow.Stages[entry].Label)
	e.setQueued(&queuedTask{Task: brief, SessionID: host.SessionID(), Stage: entry, Context: context})
	return adapter.ToolResult{Text: text, Terminate: true}, nil
}

type controlParams struct {
	Action string  `json:"action"`
	Stage  *string `json:"stage"`
	Brief  *string `json:"brief"`
}

func (e *Engine) workflowControl(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	var p controlParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return adapter.ToolResult{}, err
	}
	host := e.host
	marker, live := e.liveMarker()
	if !live {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	session := host.SessionID()
	reply := func(text string, terminate bool) (adapter.ToolResult, error) {
		return adapter.ToolResult{Text: text, Terminate: terminate}, nil
	}
	lenient := e.stagePreset(marker).LenientArgs
	switch workflow.NormalizeEnum(p.Action, lenient) {
	case "pause":
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Paused = true }); err != nil {
			return adapter.ToolResult{}, err
		}
		return reply(fmt.Sprintf(ReplyPausingFmt, workflow.Stages[marker.Stage].Label), false)
	case "resume":
		saved, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Paused = false })
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if saved.Outcome != "" {
			e.emitTransition(true, transitionLabel(marker.Stage, saved))
			e.setHandoffReady(session)
			return reply(ReplyResumingNow, true)
		}
		return reply(ReplyResumed, false)
	case "stop":
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Completed = true; st.Cancelled = true }); err != nil {
			return adapter.ToolResult{}, err
		}
		e.releaseStage(marker)
		e.finish(marker.ID, adapter.OutcomeStopped)
		return reply(ReplyStopped, false)
	}
	if p.Stage == nil || *p.Stage == "" {
		return adapter.ToolResult{}, errors.New(workflow.ErrJumpNeedsTarget)
	}
	target, ok := workflow.StageIndex(workflow.NormalizeEnum(*p.Stage, lenient))
	if !ok {
		return adapter.ToolResult{}, fmt.Errorf(ErrInvalidStageFmt, *p.Stage)
	}
	if problem := workflow.JumpProblem(marker.Stage, target, p.Brief); problem != "" {
		return adapter.ToolResult{}, errors.New(problem)
	}
	record := ""
	if marker.Stage == workflow.StageExecute {
		if saved, err := e.store.ReadState(marker.ID); err == nil && saved.Fast {
			brief := ""
			if p.Brief != nil {
				brief = strings.TrimSpace(*p.Brief)
			}
			e.fast.WriteStopReport(ctx, marker, saved, target, brief, true)
		} else if target < marker.Stage {
			record = e.executeRecord(ctx, marker.ID)
		}
	}
	if err := e.jumpLocked(marker, target, p.Brief); err != nil {
		return adapter.ToolResult{}, err
	}
	if record != "" {
		if _, err := e.store.AppendNote(marker.ID, workflow.RedoNote(target), record); err != nil {
			return adapter.ToolResult{}, err
		}
	}
	e.emitTransition(true, workflow.Stages[target].Label)
	e.setHandoffReady(session)
	return reply(fmt.Sprintf(ReplySwitchingFmt, workflow.Stages[target].Label), true)
}

// executeRecord is what an Execute that goes back left in the project, so the
// stage that redoes the work does not find it out again: the files the run
// changed, and what the last implementation pass says it changed.
func (e *Engine) executeRecord(ctx context.Context, id string) string {
	var parts []string
	if e.baseline(id) != nil {
		if files, err := e.runFiles(ctx, id); err == nil && len(files) > 0 {
			parts = append(parts, "Files the run changed so far: "+strings.Join(files, ", ")+".")
		}
	}
	if changes := strings.TrimSpace(section(e.lastImplementReport(id), "Changes")); changes != "" {
		parts = append(parts, "The last implementation pass reported:\n"+changes)
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf(ExecuteRecordFmt, strings.Join(parts, "\n\n"))
}

// lastImplementReport is the newest implementation report of the run.
func (e *Engine) lastImplementReport(id string) string {
	output := e.store.StageOutput(id, workflow.StageExecute)
	entries, err := e.store.ReadDir(output)
	if err != nil {
		return ""
	}
	var newest fs.DirEntry
	var newestAt time.Time
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "implement") || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if newest == nil || info.ModTime().After(newestAt) {
			newest, newestAt = entry, info.ModTime()
		}
	}
	if newest == nil {
		return ""
	}
	data, err := e.store.ReadFile(filepath.Join(output, newest.Name()))
	if err != nil {
		return ""
	}
	return string(data)
}

func (e *Engine) jumpLocked(marker specpkg.Marker, target int, brief *string) error {
	if problem := workflow.JumpProblem(marker.Stage, target, brief); problem != "" {
		return errors.New(problem)
	}
	text := ""
	if brief != nil {
		text = strings.TrimSpace(*brief)
	}
	if target > marker.Stage {
		if err := e.jumpBrief(e.store.RunDir(marker.ID), target, brief); err != nil {
			return err
		}
		if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, target-1), []byte(text+"\n"), 0o600); err != nil {
			return err
		}
	} else if text != "" {
		if _, err := e.store.AppendNote(marker.ID, workflow.RedoNote(target), fmt.Sprintf(RedoNoteFmt, text)); err != nil {
			return err
		}
	}
	_, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Jump = &target })
	return err
}

// unfinishedRecovery keeps a recovery pass from ending a run whose changes
// are still uncommitted: only a done Execute commits them.
func (e *Engine) unfinishedRecovery(ctx context.Context, marker specpkg.Marker, saved workflow.State, outcome workflow.Outcome) string {
	if marker.Stage != workflow.StageResearch || outcome != workflow.OutcomeDone || saved.Recoveries == 0 {
		return ""
	}
	files, err := e.ownFiles(ctx, marker.ID)
	if err != nil || len(files) == 0 {
		return ""
	}
	return fmt.Sprintf(ErrRecoveryUncommittedFmt, len(files))
}

// blockedWithCommits keeps an Execute from ending blocked while its handoff
// lists the commits only a done Execute makes: the two contradict each other.
func blockedWithCommits(marker specpkg.Marker, outcome workflow.Outcome, markdown string) string {
	if marker.Stage != workflow.StageExecute || outcome != workflow.OutcomeBlocked || strings.TrimSpace(section(markdown, commitHeading)) == "" {
		return ""
	}
	return ErrBlockedWithCommits
}

type handoffParams struct {
	Markdown string `json:"markdown"`
	Outcome  string `json:"outcome"`
}

func (e *Engine) workflowHandoff(ctx context.Context, raw json.RawMessage, onUpdate adapter.Update) (adapter.ToolResult, error) {
	var p handoffParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return adapter.ToolResult{}, err
	}
	host := e.host
	marker, ok := workflow.StageMarker(host)
	if !ok {
		return adapter.ToolResult{}, errors.New(ErrNoStageActive)
	}
	saved, err := e.store.AssertActive(marker, host.SessionID())
	if err != nil {
		return adapter.ToolResult{}, err
	}
	attempt := saved.Attempt
	outcome, ok := workflow.ParseOutcome(p.Outcome, e.stagePreset(marker).LenientArgs)
	if !ok {
		return adapter.ToolResult{}, errors.New(workflow.ErrOutcomeInvalid)
	}
	implemented := marker.Stage != workflow.StageExecute || e.store.HasWorkerReceipt(host, marker.ID, string(specpkg.Implementer.Spec().Stage))
	if !implemented && e.baseline(marker.ID) != nil {
		changed, err := e.runFiles(ctx, marker.ID)
		implemented = err == nil && len(changed) == 0
	}
	if problem := workflow.HandoffProblem(marker.Stage, outcome, implemented); problem != "" {
		return adapter.ToolResult{}, errors.New(problem)
	}
	if problem := workflow.FastProblem(marker.Stage, outcome, saved, e.fast.ReturnLabel(saved)); problem != "" {
		return adapter.ToolResult{}, errors.New(problem)
	}
	// Every refusal counts toward the cap, so a model that never writes a
	// handoff the checks take still ends the stage.
	refuse := func(problem string) (adapter.ToolResult, error) {
		if e.bumpHandoffReject(marker, attempt) >= handoffRejectCap {
			return adapter.ToolResult{}, ErrHandoffBudget
		}
		return adapter.ToolResult{Text: problem, IsError: true}, nil
	}
	if marker.Stage == workflow.StageExecute && outcome == workflow.OutcomeDone && saved.PassReviewPending != "" {
		return refuse(saved.PassReviewPending)
	}
	if problem := e.unfinishedRecovery(ctx, marker, saved, outcome); problem != "" {
		return refuse(problem)
	}
	if problem := blockedWithCommits(marker, outcome, p.Markdown); problem != "" {
		return refuse(problem)
	}
	if problem := e.unexplained(marker, outcome, p.Markdown); problem != "" {
		return refuse(problem)
	}
	problem, commitNote := e.commitProblem(ctx, marker, outcome, p.Markdown)
	if problem != "" {
		return refuse(problem)
	}
	violations, err := e.gateHandoff(ctx, marker, outcome, p.Markdown)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	path := ""
	if len(violations) == 0 {
		refusal, markdown, err := e.verifyHandoff(ctx, marker, outcome, p.Markdown, onUpdate)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if refusal != "" {
			return adapter.ToolResult{Text: refusal, IsError: true}, nil
		}
		p.Markdown = markdown
		if path, violations, err = e.saveHandoff(ctx, marker, outcome, p.Markdown); err != nil {
			return adapter.ToolResult{}, err
		}
	}
	if len(violations) > 0 {
		e.emit(EventOutputRejected, OutputRejectedData{Stage: stageName(marker.Stage), Violations: violationDetails(violations)})
		attempt := e.bumpHandoffReject(marker, attempt)
		if attempt >= handoffRejectCap {
			return adapter.ToolResult{}, ErrHandoffBudget
		}
		return adapter.ToolResult{Text: e.rejectionText(marker, violations, attempt, outcome), IsError: true}, nil
	}
	e.clearHandoffRejects(marker, attempt)
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Outcome = outcome }); err != nil {
		return adapter.ToolResult{}, err
	}
	e.emit(EventOutputAccepted, OutputAcceptedData{Stage: stageName(marker.Stage), Path: path, Outcome: string(outcome), Markdown: strings.TrimSpace(p.Markdown)})
	// The handoff ends this turn but the workflow keeps going, so open the
	// handover gap before the turn settles.
	saved.Outcome = outcome
	e.emitTransition(true, transitionLabel(marker.Stage, saved))
	e.recordMemoryObservation(marker, outcome, p.Markdown)
	e.fast.Complete(marker, saved, outcome)
	e.setHandoffReady(host.SessionID())
	note := ""
	if schema, ok := specpkg.LookupSchema(stageID(marker.Stage)); ok {
		note = schema.Over(p.Markdown)
	}
	reply := strings.TrimSpace(note + "\n" + commitNote)
	e.mu.Lock()
	e.overNote = note
	e.mu.Unlock()
	return adapter.ToolResult{Text: strings.TrimSpace(fmt.Sprintf(ReplyHandoffSavedFmt, path, outcome) + "\n" + reply), Terminate: true}, nil
}

// recordMemoryObservation journals a finished stage so the background
// consolidation pass has something to learn from. A run is counted once, on the
// handoff that ends it: a finished Execute, or a Research audit that ends the
// workflow. An append failure never fails the handoff, because memory is an
// enhancement and the run's own files are the source of truth.
func (e *Engine) recordMemoryObservation(marker specpkg.Marker, outcome workflow.Outcome, markdown string) {
	store := e.cfg.Memory
	if store == nil || outcome != workflow.OutcomeDone {
		return
	}
	if marker.Stage != workflow.StageExecute && marker.Stage != workflow.StageResearch {
		return
	}
	obs := memory.Observation{
		RunID:   marker.ID,
		Stage:   stageName(marker.Stage),
		Summary: handoffSummary(markdown),
		Paths:   handoffPaths(e.host.Cwd(), markdown),
	}
	if err := store.AppendObservation(obs, true); err != nil {
		e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyMemoryJournalFmt, err))
	}
}

const (
	refineTimeout = 12 * time.Minute

	detailModelKey     = "model"
	detailArtifactKey  = "artifact"
	detailNotesKey     = "notes"
	workerReceiptRunID = "runId"
	workerReceiptStage = "stage"
	handoffPathMaxLen  = 240
)

var errImplementerStop = errors.New("implementer: stop")

type ImplementWorker struct {
	deps Deps
	skipLedger
}

type skipLedger struct {
	mu     sync.Mutex
	ledger *failover.Ledger
}

func newSkipLedger() skipLedger { return skipLedger{ledger: failover.NewLedger(nil)} }

func (l *skipLedger) ClearSkipped() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ledger = failover.NewLedger(nil)
}

func (l *skipLedger) failoverLedger() *failover.Ledger {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ledger
}

func NewImplementWorker(deps Deps) *ImplementWorker {
	return &ImplementWorker{deps: deps.withDefaults(), skipLedger: newSkipLedger()}
}

func (w *ImplementWorker) walk(ctx context.Context, ledger *failover.Ledger, notes *[]string, try func(string) error) (string, error) {
	return failover.Walk(ctx, failover.WalkOptions{
		Slot:     string(specpkg.Implementer),
		List:     w.deps.Config.ModelConfig().ChainFor(specpkg.Implementer, w.deps.Host.Current()),
		Runnable: w.deps.runnable(ctx),
		Ledger:   ledger,
		Metrics:  w.deps.Config.Metrics,
		Try:      try,
		OnSkip: func(model, reason string) {
			*notes = append(*notes, fmt.Sprintf("%s: %s", model, reason))
		},
	})
}

func (w *ImplementWorker) Execute(ctx context.Context, params ImplementParams, onUpdate adapter.Update) (adapter.ToolResult, error) {
	return w.execute(ctx, params, ImplementNextHint, onUpdate)
}

func (w *ImplementWorker) Refine(ctx context.Context, params RefineParams, onUpdate adapter.Update) (adapter.ToolResult, error) {
	prompt := RefineInstructions
	if focus := strings.TrimSpace(params.Focus); focus != "" {
		prompt += fmt.Sprintf(RefineFocusFmt, focus)
	}
	return w.execute(ctx, ImplementParams{Prompt: prompt, RunID: params.RunID, Deadline: refineTimeout}, RefineNextHint, onUpdate)
}

func (w *ImplementWorker) execute(ctx context.Context, params ImplementParams, next string, onUpdate adapter.Update) (adapter.ToolResult, error) {
	host := w.deps.Host
	store := w.deps.Store
	if params.RunID == "" {
		return adapter.ToolResult{}, errors.New(ErrImplementerStage)
	}
	if w.deps.Loop != nil && w.deps.Loop.Exhausted(params.RunID) {
		return adapter.ToolResult{Text: ReviewLoopStopText, IsError: true}, nil
	}
	run := store.RunDir(params.RunID)
	cwdNote, err := store.ReadFile(filepath.Join(run, "cwd.txt"))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	cwd := host.Cwd()
	if strings.TrimSpace(string(cwdNote)) != cwd {
		return adapter.ToolResult{}, errors.New(ErrRunDifferentDir2)
	}
	taskBytes, err := store.ReadFile(filepath.Join(run, "task.md"))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	plan := NoPlanFile
	if planBytes, err := store.ReadFile(filepath.Join(run, "03_plan", "output", "plan.md")); err == nil {
		plan = string(planBytes)
	}
	prompt := ImplementerPrompt(string(taskBytes), plan, params.Prompt)
	if advice := frontend.Scan(cwd).Guidance(string(taskBytes) + "\n" + params.Prompt); advice != "" {
		prompt += "\n\n" + advice
	}
	if advice := design.Guidance(string(taskBytes) + "\n" + params.Prompt); advice != "" {
		prompt += "\n\n" + advice
	}
	brief := strings.TrimSpace(string(taskBytes)) + "\n\n" + strings.TrimSpace(params.Prompt)
	said := []string{string(taskBytes)}
	if overrides, err := store.ReadFile(filepath.Join(run, workflow.OverridesNote)); err == nil {
		said = append(said, string(overrides))
	}
	return w.pass(ctx, passInput{runID: params.RunID, run: run, cwd: cwd, prompt: prompt, brief: brief, said: said, next: next, deadline: params.Deadline}, onUpdate)
}

type passInput struct {
	runID, run, cwd string
	prompt, brief   string
	said            []string
	next            string
	deadline        time.Duration
}

func (w *ImplementWorker) pass(ctx context.Context, in passInput, onUpdate adapter.Update) (adapter.ToolResult, error) {
	host, store, runner := w.deps.Host, w.deps.Store, w.deps.Runner
	params := struct {
		RunID    string
		deadline time.Duration
	}{in.runID, in.deadline}
	prompt, cwd, run, next := in.prompt, in.cwd, in.run, in.next
	if block := workerMemoryBlock(w.deps.Memory, handoffPaths(in.cwd, in.brief)); block != "" {
		prompt += "\n\n" + block
	}
	rulesID := params.RunID
	if rulesID == "" {
		rulesID = "lent-" + host.NewID()
	}
	var (
		model      string
		notes      []string
		failures   []implementerFailure
		feed       *worker.Feed
		result     ImplementResult
		lastRunErr error
	)
	pass := w.deps.rules.Begin(ctx, rulesID, cwd, in.said...)
	try := func(candidate string) error {
		feed = w.deps.Monitor.Start(specpkg.Implementer, candidate, onUpdate, notes...)
		model = candidate
		result, lastRunErr = implement.RunImplementerWithRetries(ctx, runner, w.deps.Config, w.deps.client(), ImplementInput{Key: candidate, RunID: params.RunID, Prompt: prompt, Deadline: params.deadline, Cwd: cwd, Feed: feed, Mount: w.deps.mount(params.RunID), Memory: w.deps.Memory, Tools: implementerTools(cwd, w.deps.Memory, w.deps.Config.Env), Rules: pass, Review: rules.Review})
		feed.Finish(implementFeedSummary(result, lastRunErr))
		if lastRunErr != nil {
			failures = append(failures, implementerFailure{model: candidate, err: lastRunErr.Error()})
			return lastRunErr
		}
		if result.OK {
			return nil
		}
		failures = append(failures, implementerFailure{model: candidate, err: result.Error})
		if result.Killed || result.Edits != 0 {
			return errImplementerStop
		}
		kind := failover.ClassifyText(result.Error)
		if kind == failover.None && implement.QuotaError(result.Error) {
			kind = failover.RateLimit
			if failover.QuotaFailure(result.Error) {
				kind = failover.Quota
			}
		}
		if kind != failover.None {
			return failover.With(kind, errImplementerStop)
		}
		return errImplementerStop
	}
	ledger := w.failoverLedger()
	if params.RunID != "" {
		ctx = metrics.WithScope(ctx, metrics.CallScope{RunID: params.RunID})
	}
	walked, walkErr := w.walk(ctx, ledger, &notes, try)
	if walked != "" {
		model = walked
	}
	if walkErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if lastRunErr != nil {
				return adapter.ToolResult{}, lastRunErr
			}
			return adapter.ToolResult{}, ctxErr
		}
		if lastRunErr != nil && errors.Is(lastRunErr, toolloop.ErrMaxTurns) {
			details := map[string]any{detailModelKey: model}
			if len(notes) > 0 {
				details[detailNotesKey] = notes
			}
			return adapter.ToolResult{Text: fmt.Sprintf(MaxTurnsAdviceFmt, toolloop.DefaultMaxTurns), Details: details, IsError: true}, nil
		}
		if lastRunErr != nil && errors.Is(walkErr, lastRunErr) {
			return adapter.ToolResult{}, lastRunErr
		}
	}
	entries, statusErr := git.Open(cwd).Status(ctx)
	changed := strings.TrimSpace(git.StatusText("", entries))
	switch {
	case statusErr != nil:
		changed = "unknown, as git status failed: " + implement.TailRunes(statusErr.Error(), implement.ErrorTailRunes)
	case changed == "":
		changed = NoWorkingTreeChanges
	}
	if walkErr != nil {
		if len(failures) == 0 {
			details := map[string]any{DetailNoModel: true}
			if len(notes) > 0 {
				details[detailNotesKey] = notes
			}
			return adapter.ToolResult{
				Text:    fmt.Sprintf(NoImplementationModelFmt, strings.Join(notes, "; ")),
				Details: details,
				IsError: true,
			}, nil
		}
		next := ""
		if ledger.Dead(model) {
			next = ProviderSkippedNote
		}
		details := map[string]any{detailModelKey: model, "edits": result.Edits}
		if len(notes) > 0 {
			details[detailNotesKey] = notes
		}
		return adapter.ToolResult{
			Text:    fmt.Sprintf(ImplementerFailedFmt, model, implementerFailureSummary(failures), next, feed.Path(), changed),
			Details: details,
			IsError: true,
		}, nil
	}
	details := map[string]any{detailModelKey: model, "edits": result.Edits}
	if len(notes) > 0 {
		details[detailNotesKey] = notes
	}
	report := strings.TrimSpace(result.Text)
	if run == "" {
		return adapter.ToolResult{
			Text:    fmt.Sprintf(LentDoneFmt, model, result.Edits, feed.Path(), report, changed, rules.Open(rules.OpenFmt, pass.Findings(ctx))),
			Details: details,
		}, nil
	}
	artifact, err := WriteWorkerArtifact(store, filepath.Join(run, "04_execute", "output"), string(specpkg.Implementer.Spec().Stage), fmt.Sprintf(ImplementArtifactFmt, model, report, changed))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	host.AppendEntry(workflow.WorkerReceiptType, map[string]any{
		workerReceiptRunID: params.RunID,
		workerReceiptStage: string(specpkg.Implementer.Spec().Stage),
		detailArtifactKey:  artifact,
		detailModelKey:     model,
	})
	details[detailArtifactKey] = artifact
	return adapter.ToolResult{
		Text:    fmt.Sprintf(ImplementationDoneFmt, model, result.Edits, artifact, feed.Path(), rules.Open(rules.OpenFmt, pass.Findings(ctx))+next),
		Details: details,
	}, nil
}

func RunImplementer(ctx context.Context, runner adapter.Runner, cfg WorkerConfig, client *llm.Client, in ImplementInput) (ImplementResult, error) {
	if in.Tools == nil {
		in.Tools = implementerTools(in.Cwd, in.Memory, cfg.Env)
	}
	if in.Review == nil {
		in.Review = rules.Review
	}
	return implement.RunImplementer(ctx, runner, cfg, client, in)
}

type implementerFailure struct {
	model string
	err   string
}

func implementerFailureSummary(failures []implementerFailure) string {
	if len(failures) == 1 {
		return failures[0].err
	}
	parts := make([]string, 0, len(failures))
	for _, failure := range failures {
		parts = append(parts, fmt.Sprintf("%s: %s", failure.model, failure.err))
	}
	return strings.Join(parts, "; ")
}

func implementFeedSummary(result ImplementResult, runErr error) string {
	if runErr != nil {
		return worker.Outcome(runErr)
	}
	if result.Killed {
		return worker.Killed
	}
	if !result.OK {
		return worker.Failure(result.Error)
	}
	return worker.Done
}

const (
	ToolMemoryRead  = memorytool.ReadName
	ToolMemoryWrite = memorytool.WriteName
)

func workerMemoryBlock(store *memory.Store, paths []string) string {
	if store == nil {
		return ""
	}
	block, _ := store.RenderFor(paths, memory.ModeWorker)
	return block.String()
}

func (w *DiscoverWorker) memoryBlock(paths []string) string {
	return workerMemoryBlock(w.deps.Memory, paths)
}

func implementerTools(cwd string, store *memory.Store, env []string) []toolloop.Tool {
	tools := implementerCodeTools(cwd, env)
	if store != nil {
		tools = append(tools, memorytool.WorkerRead(store))
	}
	return tools
}

func handoffSummary(markdown string) string {
	return base.Head(strings.TrimSpace(markdown), memoryJournalSummaryBytes)
}

func handoffPaths(root, markdown string) []string {
	out := make([]string, 0, memoryJournalPathLimit)
	seen := make(map[string]bool, memoryJournalPathLimit)
	for _, field := range strings.Fields(markdown) {
		token, _, _ := strings.Cut(strings.Trim(field, "`'\",.;:()[]*"), ":")
		if token == "" || len(token) > handoffPathMaxLen || seen[token] || !filepath.IsLocal(token) {
			continue
		}
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(token))); err != nil || info.IsDir() {
			continue
		}
		seen[token] = true
		out = append(out, token)
		if len(out) >= memoryJournalPathLimit {
			break
		}
	}
	return out
}

const (
	memoryJournalSummaryBytes = 1600
	memoryJournalPathLimit    = 16
)
