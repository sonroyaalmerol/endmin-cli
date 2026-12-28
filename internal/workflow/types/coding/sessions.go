package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/evidence"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/rules"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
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
	e.scopeMu.Lock()
	e.scopeTurns = nil
	e.scopeMu.Unlock()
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
	if block := e.scopeTurnBlock(ctx, marker, ev); block != nil {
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

func (e *Engine) finish(id string, outcome adapter.Outcome) {
	if e.cfg.Finish == nil {
		return
	}
	report, _ := e.lastHandoff(id)
	e.cfg.Finish(adapter.Finished{Workflow: Name, RunID: id, Outcome: outcome, Report: report, Value: remainingValue(report), Checks: e.evidence.LatestChecks(id)})
}

const remainingHeading = "Remaining risks"

var remainingBullet = regexp.MustCompile(`^(?:[-*+]|\d+[.)])\s+`)

func remainingValue(report string) json.RawMessage {
	out := adapter.Remaining{Remaining: []string{}}
	var items []string
	inFence := false
	for line := range strings.SplitSeq(evidence.SectionBody(report, remainingHeading), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		}
		if !inFence && remainingBullet.MatchString(trimmed) {
			items = append(items, remainingBullet.ReplaceAllString(trimmed, ""))
			continue
		}
		if trimmed == "" && !inFence {
			continue
		}
		text := trimmed
		if inFence {
			text = line
		}
		if len(items) == 0 {
			items = append(items, trimmed)
			continue
		}
		items[len(items)-1] += "\n" + text
	}
	for _, item := range items {
		if item == "" || strings.EqualFold(strings.TrimSuffix(item, "."), "none") {
			continue
		}
		out.Remaining = append(out.Remaining, item)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	return raw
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
		extra := append(e.kickoffExtra(current), e.frontendAdvice(marker)...)
		if marker.Stage == workflow.StageExecute {
			if note := e.executeProgress(marker.ID); note != "" {
				extra = append(extra, note)
			}
		}
		kickoff, err := e.store.Kickoff(marker.ID, marker.Stage, extra)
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
	e.announceTransition(ctx, marker)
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
func (e *Engine) announceTransition(ctx context.Context, marker specpkg.Marker) {
	saved := e.transitionState(marker)
	e.emitTransition(true, transitionLabel(marker.Stage, saved, e.recoveryProgressed(ctx, marker, saved)))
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
		_, err := e.startStage(ctx, specpkg.Marker{ID: marker.ID, Stage: *saved.Jump}, workflow.State{Paused: false, Recoveries: saved.Recoveries, NoFast: saved.NoFast || saved.FastTripped, Trails: recoverTrails(saved.Trails)})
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
		revised := false
		reasonKey := progress.Key(progress.Normalize(reason))
		handoffKey := progress.Key(output.Markdown)
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
			if slices.Contains(st.Trails[trailReviseReason], reasonKey) || slices.Contains(st.Trails[trailReviseHandoff], handoffKey) {
				return
			}
			addTrail(st, trailReviseReason, reasonKey)
			addTrail(st, trailReviseHandoff, handoffKey)
			revised = true
		}); err != nil {
			return err
		}
		if revised {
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
	progressed := true
	if saved.Outcome == workflow.OutcomeBlocked {
		tree := e.treeKey(ctx, marker.ID, nil)
		updated, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
			progressed = addTrail(st, trailRecover, tree)
		})
		if err != nil {
			return err
		}
		saved = updated
	}
	step := runTransition(marker.Stage, saved, progressed, !auto && saved.Escalated)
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
			host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyEscalatedFmt, path))
		}
		return nil
	case workflow.TransitionRecover:
		if err := e.writeRecovery(ctx, marker.ID, recoveries+1, path, saved); err != nil {
			return err
		}
		host.Notify(specpkg.LevelInfo, fmt.Sprintf(NotifyRecoveryFmt, workflow.Stages[marker.Stage].Label, recoveries+1))
		_, err := e.startStage(ctx, specpkg.Marker{ID: marker.ID, Stage: workflow.StageResearch}, workflow.State{Paused: saved.Paused, Recoveries: recoveries + 1, NoFast: saved.NoFast || (saved.Fast && saved.FastTripped), Trails: recoverTrails(saved.Trails)})
		return err
	default:
		carry := workflow.State{Paused: saved.Paused, Recoveries: recoveries, Trails: recoverTrails(saved.Trails)}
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

const (
	recoverySummaryBytes = 12000
	recoveryListBytes    = 1500

	recoveryHeading      = "\n## Run record at this recovery\n"
	recoveryAttemptsFmt  = "Passes: %d implementation, %d refine, %d failed.\n"
	recoveryFilesFmt     = "\n### Files the run modified\n%s\n"
	recoveryTestsFmt     = "\n### Failing tests of the latest check\n%s\n"
	recoveryNoContextFmt = "\nThe working context is unavailable: %v\n"
	recoveryNoFilesFmt   = "\nThe modified files are unavailable: %v\n"
)

func (e *Engine) writeRecovery(ctx context.Context, id string, num int, handoff string, saved workflow.State) error {
	note, err := e.store.CopyRecovery(id, num, handoff)
	if err != nil {
		return err
	}
	return e.store.AppendFile(note, []byte(e.recoverySummary(ctx, id, saved)), 0o600)
}

func (e *Engine) recoverySummary(ctx context.Context, id string, saved workflow.State) string {
	var out base.TextBuffer
	out.Add(recoveryHeading)
	out.Addf(recoveryAttemptsFmt, saved.ImplementCalls, saved.RefineCalls, saved.WorkerFailures)
	files, err := e.runFiles(ctx, id)
	if err != nil {
		out.Addf(recoveryNoFilesFmt, err)
	}
	if saved.Fast {
		files = mergeSorted(files, e.fast.ChangedFiles(id, saved))
	}
	if len(files) > 0 {
		out.Addf(recoveryFilesFmt, base.ClipBytes(strings.Join(files, "\n"), recoveryListBytes))
	}
	var tests []string
	for _, test := range e.evidence.FailedTests(id) {
		tests = append(tests, test.Package+" "+test.Name)
	}
	if len(tests) > 0 {
		out.Addf(recoveryTestsFmt, base.ClipBytes(strings.Join(tests, "\n"), recoveryListBytes))
	}
	standing, err := e.store.WorkingContext(id, working.Input{})
	if err != nil {
		out.Addf(recoveryNoContextFmt, err)
	}
	out.Add("\n" + standing + "\n")
	return base.ClipBytes(out.String(), recoverySummaryBytes)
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
			e.emitTransition(true, transitionLabel(marker.Stage, saved, e.recoveryProgressed(ctx, marker, saved)))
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

const passReviewExhaustedFmt = "Review findings are still open and the implementer stopped making progress in this stage. Answer each finding under ## " + evidence.DeviationsHeading + " and hand off with outcome done, or end Execute with outcome blocked and the evidence.\n\n%s"

func implementExhausted(s workflow.State) bool {
	return s.Stalled != ""
}

func hasDeviations(markdown string) bool {
	body := strings.ToLower(strings.TrimSpace(section(markdown, evidence.DeviationsHeading)))
	body = strings.Trim(body, " \t\r\n-.*_`")
	return body != "" && body != "none" && body != "n/a"
}

func pendingFindings(pending string) (string, bool) {
	header := fmt.Sprintf(PassReviewChangesFmt, ToolImplementWorkerName)
	_, after, found := strings.Cut(pending, header)
	if !found {
		return "", false
	}
	return strings.TrimSpace(after), true
}

func pendingReason(pending string) string {
	reason := strings.TrimPrefix(strings.TrimSpace(pending), PassReviewWaiting)
	reason, _, _ = strings.Cut(reason, fmt.Sprintf(PassReviewChangesFmt, ToolImplementWorkerName))
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return VerifyNoVerdict
	}
	return reason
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
	refuse := func(problem string) (adapter.ToolResult, error) {
		if e.refusedBefore(ctx, marker, problem) {
			return adapter.ToolResult{}, ErrHandoffBudget
		}
		return adapter.ToolResult{Text: problem, IsError: true}, nil
	}
	if marker.Stage == workflow.StageExecute && outcome == workflow.OutcomeDone {
		retried, err := e.retryMissedReview(ctx, marker.ID, onUpdate)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if retried {
			if saved, err = e.store.ReadState(marker.ID); err != nil {
				return adapter.ToolResult{}, err
			}
		}
	}
	prior, incomplete, settleReview := "", "", false
	if marker.Stage == workflow.StageExecute && outcome == workflow.OutcomeDone && saved.PassReviewPending != "" {
		pending := saved.PassReviewPending
		findings, changes := pendingFindings(pending)
		switch {
		case !changes:
			if !implementExhausted(saved) {
				return refuse(pending)
			}
			incomplete, settleReview = pendingReason(pending), true
		case !hasDeviations(p.Markdown):
			if implementExhausted(saved) {
				return refuse(fmt.Sprintf(passReviewExhaustedFmt, findings))
			}
			return refuse(pending)
		default:
			prior, settleReview = findings, true
			if strings.HasPrefix(pending, PassReviewWaiting) {
				incomplete = pendingReason(pending)
			}
		}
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
		refusal, markdown, err := e.verifyHandoff(ctx, marker, outcome, p.Markdown, prior, incomplete, onUpdate)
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
		text := e.rejectionText(marker, violations, outcome)
		if e.refusedBefore(ctx, marker, text) {
			return adapter.ToolResult{}, ErrHandoffBudget
		}
		return adapter.ToolResult{Text: text, IsError: true}, nil
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Outcome = outcome
		delete(st.Trails, trailHandoff)
		if settleReview {
			st.PassReviewPending = ""
		}
	}); err != nil {
		return adapter.ToolResult{}, err
	}
	e.emit(EventOutputAccepted, OutputAcceptedData{Stage: stageName(marker.Stage), Path: path, Outcome: string(outcome), Markdown: strings.TrimSpace(p.Markdown)})
	// The handoff ends this turn but the workflow keeps going, so open the
	// handover gap before the turn settles.
	saved.Outcome = outcome
	e.emitTransition(true, transitionLabel(marker.Stage, saved, e.recoveryProgressed(ctx, marker, saved)))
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

	detailModelKey      = "model"
	detailArtifactKey   = "artifact"
	detailNotesKey      = "notes"
	detailUnsubmitted   = "unsubmitted"
	detailRecentTools   = "recentTools"
	detailPartialReport = "partialReport"
	// partialReportBytes bounds what a resumed worker is shown inline; the
	// rest stays readable through the spill note.
	partialReportBytes = 4096
	workerReceiptRunID = "runId"
	workerReceiptStage = "stage"
	handoffPathMaxLen  = 240
)

var errImplementerStop = errors.New("implementer: stop")

type ImplementWorker struct {
	deps Deps
	skipLedger
	semantic       codegraphtools.Semantic
	priorFailures  func(runID string) []projectcheck.TestID
	recordMutation func(ctx context.Context, runID string, mutation toolloop.MutationResult) error
	recentEvidence func(ctx context.Context, runID string) string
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
	run := store.RunDir(params.RunID)
	cwdNote, err := store.ReadFile(filepath.Join(run, "cwd.txt"))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	cwd := host.Cwd()
	if strings.TrimSpace(string(cwdNote)) != cwd {
		return adapter.ToolResult{}, errors.New(ErrRunDifferentDir2)
	}
	taskBytes, err := store.ReadFile(filepath.Join(run, workflow.TaskNote))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	plan := NoPlanFile
	if planBytes, err := store.ReadFile(store.ArtifactPath(params.RunID, workflow.StagePlan)); err == nil {
		plan = w.briefPlan(ctx, params.RunID, string(planBytes), params.PlanStep)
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
	var addDirs []string
	if host != nil {
		addDirs = host.AddDirs()
	}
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
	checked := implement.NewProjectChecked(ctx, cwd)
	if w.priorFailures != nil {
		checked.AddFailedTests(w.priorFailures(params.RunID))
	}
	var mutated func(toolloop.MutationResult)
	if w.recordMutation != nil && params.RunID != "" {
		mutated = func(mutation toolloop.MutationResult) {
			if err := w.recordMutation(ctx, params.RunID, mutation); err != nil {
				feed.Add("mutation evidence not saved: " + err.Error())
			}
		}
	}
	try := func(candidate string) error {
		feed = w.deps.Monitor.Start(specpkg.Implementer, candidate, onUpdate, notes...)
		model = candidate
		result, lastRunErr = implement.RunImplementerWithRetries(ctx, runner, w.deps.Config, w.deps.client(), ImplementInput{Key: candidate, RunID: params.RunID, Prompt: prompt, Deadline: params.deadline, Cwd: cwd, AddDirs: addDirs, Feed: feed, Mount: w.deps.mount(params.RunID), Memory: w.deps.Memory, Tools: append(implementerTools(cwd, w.deps.Memory, w.deps.Config.Env), w.semanticTools(cwd, addDirs)...), Rules: pass, Checked: checked, Review: rules.Review, Mutated: mutated})
		feed.Finish(implementFeedSummary(result, lastRunErr))
		if lastRunErr != nil {
			failures = append(failures, implementerFailure{model: candidate, err: lastRunErr.Error()})
			return lastRunErr
		}
		if result.OK {
			return nil
		}
		failures = append(failures, implementerFailure{model: candidate, err: result.Error})
		if result.Killed || result.Unverified || result.Edits != 0 {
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
			return failover.With(kind, fmt.Errorf("%w: %s", errImplementerStop, result.Error))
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
		if errors.Is(lastRunErr, toolloop.ErrMaxTurns) || errors.Is(lastRunErr, toolloop.ErrNoSubmission) || errors.Is(lastRunErr, specpkg.ErrInvalidOutput) {
			details := map[string]any{detailModelKey: model, detailUnsubmitted: true, detailRecentTools: feed.RecentTools(), "edits": result.Edits}
			if len(notes) > 0 {
				details[detailNotesKey] = notes
			}
			reason := MaxTurnsAdvice
			if errors.Is(lastRunErr, toolloop.ErrNoSubmission) {
				reason = UnsubmittedText
			}
			if errors.Is(lastRunErr, specpkg.ErrInvalidOutput) {
				reason = lastRunErr.Error()
			}
			if result.Text != "" {
				reason = fmt.Sprintf(PartialReportFmt, result.Text)
				details[detailPartialReport] = spill.Clip(result.Text, partialReportBytes)
			}
			if path := feed.Path(); path != "" {
				reason += fmt.Sprintf(ActivityLogFmt, path)
			}
			return adapter.ToolResult{Text: reason, Details: details, IsError: true}, nil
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
	tools := codegraphtools.LoopTools(cwd, env)
	if store != nil {
		tools = append(tools, memorytool.WorkerTools(store, cwd)...)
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

var passArtifact = regexp.MustCompile(`^(implement|review)(-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12})?\.md$`)

// Prior reports are context, never proof that a pass was approved.
func (e *Engine) executeProgress(id string) string {
	dir := e.store.StageOutput(id, workflow.StageExecute)
	files, err := e.store.ReadDir(dir)
	if err != nil {
		return ""
	}
	var reports []fs.FileInfo
	for _, file := range files {
		if !passArtifact.MatchString(file.Name()) {
			continue
		}
		if info, err := file.Info(); err == nil && info.Mode().IsRegular() {
			reports = append(reports, info)
		}
	}
	if len(reports) == 0 {
		return ""
	}
	slices.SortFunc(reports, func(a, b fs.FileInfo) int {
		if order := b.ModTime().Compare(a.ModTime()); order != 0 {
			return order
		}
		return strings.Compare(a.Name(), b.Name())
	})
	var paths []string
	for _, report := range reports[:min(6, len(reports))] {
		paths = append(paths, filepath.Join(dir, report.Name()))
	}
	return "Previous Execute work exists. Use read_file on these recent reports and compare the plan and current changes before dispatching workers. Confirm the last approved step from review evidence. Resume unfinished work without repeating approved steps. A report name alone does not establish approval. Recent reports: " + strings.Join(paths, ", ")
}
