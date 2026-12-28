package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	projectfiles "github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/kept"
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
	e.baseTools = nil
	e.mu.Unlock()
	e.discover.ClearAwaiting()
	e.discover.ClearSkipped()
	e.impl.ClearSkipped()
	e.scope.Reset()
}

func (e *Engine) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*workflow.Block, map[string]any) {
	marker, gated := e.gatedMarker()
	if !gated {
		return nil, nil
	}
	e.noteToolCall(ev)
	if reason := e.nativeVirtual(marker, ev); reason != "" {
		return &workflow.Block{Block: true, Reason: reason}, nil
	}
	if block := e.fast.Block(ctx, marker, ev.ToolName, ev.Input); block != nil {
		return block, nil
	}
	if block := e.scope.Block(ctx, marker, ev); block != nil {
		return block, nil
	}
	return e.decide(ctx, marker, ev)
}

func writesDesign(input map[string]any) bool {
	action, ok := input["action"].(string)
	return !ok || design.Writes(action)
}

func cloneInput(input map[string]any) map[string]any {
	out := make(map[string]any, len(input)+1)
	maps.Copy(out, input)
	return out
}

func (e *Engine) nativeVirtual(marker specpkg.Marker, ev adapter.ToolCallEvent) string {
	switch ev.ToolName {
	case "read", "ls", "grep", "find", "edit", "write":
	default:
		return ""
	}
	paths := toolloop.InputEditPaths(ev.Input)
	if path, ok := ev.Input["path"].(string); ok {
		paths = append(paths, path)
	}
	for _, path := range paths {
		if reason := e.nativeVirtualProblem(marker, ev.ToolName, path); reason != "" {
			return reason
		}
	}
	return ""
}

func (e *Engine) noteToolCall(ev adapter.ToolCallEvent) {
	raw, err := json.Marshal(ev.Input)
	if err != nil {
		raw = []byte(fmt.Sprintf("%v", ev.Input))
	}
	key := progress.Key(ev.ToolName, string(raw))
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.seenCalls == nil {
		e.seenCalls = map[string]struct{}{}
	}
	if _, ok := e.seenCalls[key]; !ok {
		e.seenCalls[key] = struct{}{}
		e.repairFresh = true
	}
}

func (e *Engine) reserveScoutCall(id, prompt string) string {
	refusal := ""
	if _, err := e.store.UpdateState(id, func(s *workflow.State) {
		switch {
		case len(s.Trails["scoutStopped"]) > 0:
			refusal = workflow.ErrScoutStalled
		case !addTrail(s, "scoutPrompt", progress.Key(progress.Normalize(prompt))):
			refusal = workflow.ErrScoutRepeat
		}
	}); err != nil {
		return ""
	}
	return refusal
}

func (e *Engine) recordScoutResult(id string, res adapter.ToolResult, callErr error) {
	marker, live := e.liveMarker()
	if !live || marker.Stage != workflow.StageResearch || marker.ID != id {
		return
	}
	trail := "scoutReport"
	text := res.Text
	if callErr != nil || res.IsError {
		trail = "scoutFailure"
	}
	if callErr != nil {
		text = callErr.Error()
	}
	_, err := e.store.UpdateState(id, func(s *workflow.State) {
		if !addTrail(s, trail, progress.Key(progress.Normalize(text))) {
			addTrail(s, "scoutStopped", trail)
		}
	})
	if err != nil {
		return
	}
}

func (e *Engine) reserveImplementCall(id string) string {
	return e.reservePass(id, workflow.ErrImplementCapFmt, func(s *workflow.State) *int {
		return &s.ImplementCalls
	}, func(s *workflow.State) string {
		return s.Stalled
	})
}

func (e *Engine) reserveRefineCall(id string) string {
	return e.reservePass(id, workflow.ErrRefineCapFmt, func(s *workflow.State) *int {
		return &s.RefineCalls
	}, func(s *workflow.State) string {
		return s.RefineStalled
	})
}

func (e *Engine) reservePass(id, refusalFmt string, count func(*workflow.State) *int, stalled func(*workflow.State) string) string {
	refusal := ""
	if _, err := e.store.UpdateState(id, func(s *workflow.State) {
		if reason := stalled(s); reason != "" {
			refusal = fmt.Sprintf(refusalFmt, reason)
			return
		}
		n := count(s)
		*n++
	}); err != nil {
		return ""
	}
	return refusal
}

// runTransition is where a saved handoff goes. Execute blocked because no
// implementation model could run goes to the user: a recovery pass would
// design the same change again and block on the same models.
func runTransition(stage int, saved workflow.State, progressed, override bool) workflow.Transition {
	step := workflow.PlanTransition(stage, saved.Outcome, progressed, override)
	if step.Kind == workflow.TransitionRecover && stage == workflow.StageExecute && saved.NoImplementer && !override {
		return workflow.Transition{Kind: workflow.TransitionEscalate}
	}
	return step
}

func recoverTrails(trails map[string]progress.Trail) map[string]progress.Trail {
	if len(trails[trailRecover]) == 0 {
		return nil
	}
	return map[string]progress.Trail{trailRecover: slices.Clone(trails[trailRecover])}
}

func (e *Engine) recoveryProgressed(ctx context.Context, marker specpkg.Marker, saved workflow.State) bool {
	if saved.Outcome != workflow.OutcomeBlocked {
		return true
	}
	return !slices.Contains(saved.Trails[trailRecover], e.treeKey(ctx, marker.ID, nil))
}

const (
	stalledTree        = "the tree did not change"
	stalledFindings    = "the review repeated the same findings"
	stalledCall        = "the same call repeated"
	stalledRefine      = "the refine tree repeated"
	trailOpen          = "open"
	trailFindings      = "findings"
	trailRefineOpen    = "refine-open"
	trailRecover       = "recover"
	trailHandoff       = "handoff"
	trailVerifyReport  = "verify-report"
	trailVerifyTree    = "verify-tree"
	trailReviseReason  = "revise-reason"
	trailReviseHandoff = "revise-handoff"
)

type passKind int

const (
	passImplement passKind = iota
	passRefine
)

func addTrail(s *workflow.State, name, key string) bool {
	if s.Trails == nil {
		s.Trails = map[string]progress.Trail{}
	}
	trail := s.Trails[name]
	fresh := trail.Add(key)
	s.Trails[name] = trail
	return fresh
}

func (e *Engine) recordImplementResult(ctx context.Context, id, prompt string, changed []string, res adapter.ToolResult, callErr error, kind passKind) (int, bool) {
	marker, live := e.liveMarker()
	if !live || marker.Stage != workflow.StageExecute || marker.ID != id {
		return 0, false
	}
	failed := callErr != nil || res.IsError
	verdict, findings := e.passVerdict(id)
	tree := e.treeKey(ctx, id, changed)
	tracked := e.inRepository(ctx)
	st, err := e.store.UpdateState(id, func(s *workflow.State) {
		s.NoImplementer = callErr == nil && res.Details[DetailNoModel] == true
		if failed {
			s.WorkerFailures++
		}
		if kind == passRefine {
			if failed {
				if !addTrail(s, trailRefineOpen, progress.Key(trailRefineOpen, tree)) && tracked && s.RefineStalled == "" {
					s.RefineStalled = stalledTree
				}
				return
			}
			fresh := addTrail(s, "refine", progress.Key(tree))
			if len(changed) == 0 && tracked && s.RefineStalled == "" {
				s.RefineStalled = stalledTree
			}
			if !fresh && tracked && s.RefineStalled == "" {
				s.RefineStalled = stalledRefine
			}
			return
		}
		if !failed && verdict == passApproved {
			if !addTrail(s, "approved", progress.Key("approved", prompt, tree)) && s.Stalled == "" {
				s.Stalled = stalledCall
			}
			return
		}
		if !addTrail(s, trailOpen, progress.Key(trailOpen, tree)) && tracked && s.Stalled == "" {
			s.Stalled = stalledTree
		}
		if !failed && verdict == passChanges {
			if !addTrail(s, trailFindings, progress.Key(trailFindings, progress.Normalize(findings))) && s.Stalled == "" {
				s.Stalled = stalledFindings
			}
		}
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
	}
	return e.onInputSessions(ctx, ev)
}

// onInputSessions steers the run under way. A message with no run under way
// is the stage session's to answer: starting runs is home's.
func (e *Engine) onInputSessions(_ context.Context, ev adapter.InputEvent) adapter.InputResult {
	if marker, live := e.syncSession(); live {
		if res, ok := e.beginOnInput(marker, ev); ok {
			return res
		}
		e.resumeOnInput(marker, ev)
	}
	return adapter.InputResult{}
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
	if saved.Waiting != "" {
		// The turn ended with a call; the run carries on once it ended.
		e.endTransition()
		return
	}
	if saved.Outcome != "" {
		e.advanceSaved(ctx, marker, saved)
		return
	}
	if saved.Escalated || ctx.Err() != nil {
		e.endTransition()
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
func (e *Engine) advanceSaved(ctx context.Context, marker specpkg.Marker, saved workflow.State) {
	if saved.Paused {
		return
	}
	next := NextAuto
	if saved.Escalated {
		next = NextOperator
	}
	e.emitTransition(true, transitionLabel(marker.Stage, saved, e.recoveryProgressed(ctx, marker, saved)))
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
	saved, err := e.store.ReadState(marker.ID)
	if err == nil {
		err = e.appendOverride(marker.ID, workflow.Stages[marker.Stage].Label, saved.Attempt, text)
	}
	if err != nil {
		e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
		return adapter.InputResult{}, false
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		if st.Outcome == "" {
			st.Escalated = false
		}
	}); err != nil {
		e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
		return adapter.InputResult{Action: adapter.InputHandled}, true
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
	if err := e.appendOverride(marker.ID, workflow.Stages[marker.Stage].Label, saved.Attempt, text); err != nil {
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
	next := uniqueTools(slices.Clone(base))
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
		wanted = uniqueTools(append(slices.Clone(base), wanted...))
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

func (e *Engine) startStage(ctx context.Context, marker specpkg.Marker, carry workflow.State) (bool, error) {
	return e.openStage(ctx, marker, carry, e.host.Current())
}

func (e *Engine) openStage(ctx context.Context, marker specpkg.Marker, carry workflow.State, primary *specpkg.Current) (bool, error) {
	if marker.Stage == workflow.StageExecute {
		// What the run changes is told from this. A failure leaves no note,
		// so the implementer's first pass tries again.
		if err := e.beginRun(ctx, marker.ID); err != nil {
			e.host.Notify(specpkg.LevelWarning, strings.TrimSpace(fmt.Sprintf(baselineFailedFmt, err)))
		}
	}
	if primary != nil && primary.ID == "" {
		// A run resumed without a session has no model yet to inherit: the
		// stage session picks one as any first session does.
		primary = nil
	}
	data, err := json.Marshal(specpkg.Marker{ID: marker.ID, Stage: marker.Stage, Primary: primary})
	if err != nil {
		return false, err
	}
	entries := []specpkg.Entry{{Type: workflow.MarkerType, Data: data}}
	// Only a replacement session for this stage inherits its evidence.
	if carry.SessionID != "" && carry.Stage == marker.Stage {
		for _, raw := range append(carry.Receipts, e.receipts(marker.ID)...) {
			entries = append(entries, specpkg.Entry{Type: workflow.WorkerReceiptType, Data: raw})
		}
	}
	carry.Receipts = nil
	spec := specpkg.NewSessionSpec{
		Entries: entries,
		Setup: func(sessionID string) error {
			attempt, err := e.nextAttempt(marker.ID)
			if err != nil {
				return err
			}
			carry.SessionID, carry.Stage, carry.Attempt = sessionID, marker.Stage, attempt
			return e.store.SaveState(marker.ID, carry)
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

// receipts are the worker receipts of run id in the session.
func (e *Engine) receipts(id string) []json.RawMessage {
	return slices.DeleteFunc(e.host.CustomEntries(workflow.WorkerReceiptType), func(raw json.RawMessage) bool {
		var receipt struct {
			RunID string `json:"runId"`
		}
		return json.Unmarshal(raw, &receipt) != nil || receipt.RunID != id
	})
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

func (e *Engine) startPass(ctx context.Context, run, assignment string) (kept.Pass, error) {
	pass := e.watchPass(ctx, run)
	if run == "" {
		return pass, nil
	}
	before := pass.Snapshot(ctx)
	_, err := e.store.UpdateState(run, func(s *workflow.State) {
		s.Worker = &workflow.WorkerPass{Assignment: assignment, Before: before}
	})
	return pass, err
}

func (e *Engine) finishPass(ctx context.Context, run string, pass kept.Pass, res *adapter.ToolResult, callErr error) ([]string, error) {
	if run == "" {
		return nil, callErr
	}
	inspect, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	changed, err := pass.Finish(inspect)
	if err != nil {
		return changed, errors.Join(callErr, err)
	}
	stop := workerStop(*res, callErr)
	var check string
	if stop != "submitted" {
		if summary := e.evidence.Verification(inspect, run); len(summary) > 0 {
			check = summary[0]
		}
	}
	_, err = e.store.UpdateState(run, func(s *workflow.State) {
		if s.Worker == nil {
			return
		}
		s.Worker.Stop = stop
		s.Worker.Verification = check
		s.Worker.RecentTools, _ = res.Details[detailRecentTools].(string)
		s.Worker.Changed = changed
		if len(changed) > 0 {
			holdChanges(s, res.Details[detailUnsubmitted] != true)
		}
	})
	if stop != "submitted" && len(changed) > 0 {
		res.Text += passChanged(changed) + "\nThese edits still require review. Recheck the current files and continue only unfinished work."
		if check != "" {
			res.Text += "\n" + check
		}
	}
	return changed, errors.Join(callErr, err)
}

func holdChanges(s *workflow.State, retry bool) {
	s.PassReviewFiles = mergeSorted(s.PassReviewFiles, s.Worker.Changed)
	if retry {
		s.PassReviewMissed = s.Worker.Assignment
	}
	if s.PassReviewPending == "" {
		s.PassReviewPending = PassReviewWaiting
	}
}

func workerStop(res adapter.ToolResult, err error) string {
	switch {
	case err == nil && !res.IsError:
		return "submitted"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded) || res.Details["killed"] == true:
		return "execution timeout"
	case errors.Is(err, toolloop.ErrMaxTurns):
		return "turn budget exhausted"
	case res.Details[detailUnsubmitted] == true:
		return "missing report"
	case res.Details[DetailNoModel] == true:
		return "model unavailable"
	case err == nil && strings.Contains(res.Text, "Implementation blocked:"):
		return "blocked"
	}
	if err == nil {
		err = errors.New(res.Text)
	}
	if failover.IsContextOverflow(err) {
		return "context overflow"
	}
	if kind := failover.Classify(err); kind != failover.None {
		return failover.Label(kind)
	}
	return "failed"
}

func (e *Engine) reconcileWorker(ctx context.Context, run string, saved workflow.State) (workflow.State, error) {
	worker := saved.Worker
	if worker == nil || worker.Stop != "" {
		return saved, nil
	}
	var files []string
	if worker.Before.Prints != nil {
		var err error
		files, err = projectfiles.Since(ctx, e.host.Cwd(), worker.Before)
		if err != nil {
			return saved, err
		}
	}
	return e.store.UpdateState(run, func(s *workflow.State) {
		if s.Worker == nil || s.Worker.Stop != "" {
			return
		}
		s.Worker.Stop = "interrupted"
		s.Worker.Changed = files
		if len(files) > 0 {
			holdChanges(s, true)
			s.PassReviewPending += "\nThe daemon stopped during the pass. Verify which changes belong to the task before committing."
		}
	})
}
