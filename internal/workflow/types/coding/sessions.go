package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/browser"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/glossaries"
)

func (e *Engine) presetFor(cur *specpkg.Current) specpkg.Preset {
	if cur == nil {
		return e.cfg.Models.PresetFor("", "")
	}
	return e.cfg.Models.PresetFor(cur.Provider, cur.ID)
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

func (e *Engine) OnToolCall(ctx context.Context, ev ToolCallEvent) (*workflow.Block, map[string]any) {
	marker, live := e.liveMarker()
	if !live {
		return e.adhocGate(ev), nil
	}
	if reason := e.nativeVirtual(ev); reason != "" {
		return &workflow.Block{Block: true, Reason: reason}, nil
	}
	if block := e.fastBreakerBlock(ctx, marker, ev.ToolName, ev.Input); block != nil {
		return block, nil
	}
	if block := e.scopeTurnBlock(ctx, marker, ev); block != nil {
		return block, nil
	}
	switch ev.ToolName {
	case ToolWorkflowRead, ToolWorkflowHandoffRead, ToolWorkflowLs, ToolWorkflowGrep,
		ToolWorkflowCheck, ToolWorkflowEvidence, ToolMemoryRead, ToolMemoryWrite,
		ToolGetSymbols, ToolCodeSymbols, ToolCodeDefinition, ToolCodeCallers, ToolCodeCallees, ToolCodeImpact:
		return nil, nil
	}
	if ev.ToolName == glossaries.Name {
		if marker.Stage != workflow.StageExecute && glossaries.Changes(ev.Input) {
			return &workflow.Block{Block: true, Reason: "terms change in the Execute stage: preview works here, so plan the change and make it there"}, nil
		}
		return nil, nil
	}
	// Looking at pages and drawing changes nothing in the project.
	if ev.ToolName == browser.Name || ev.ToolName == design.Name && !writesDesign(ev.Input) {
		return nil, nil
	}
	switch ev.ToolName {
	case ToolDiscoverWorkerName:
		block, input := bindStageWorker(marker, ev.Input)
		if block != nil || marker.Stage != workflow.StageResearch {
			return block, input
		}
		if reason := e.reserveScoutCall(marker.ID); reason != "" {
			return &workflow.Block{Block: true, Reason: reason}, nil
		}
		return nil, input
	case ToolImplementWorkerName, ToolRefineWorkerName:
		if marker.Stage != workflow.StageExecute {
			return &workflow.Block{Block: true, Reason: workflow.ErrImplementWorkerStage}, nil
		}
		reserve := e.reserveImplementCall
		if ev.ToolName == ToolRefineWorkerName {
			reserve = e.reserveRefineCall
		}
		if reason := reserve(marker.ID); reason != "" {
			return &workflow.Block{Block: true, Reason: reason}, nil
		}
		input := cloneInput(ev.Input)
		input["runId"] = marker.ID
		return nil, input
	}
	if marker.Stage == workflow.StageExecute && (ev.ToolName == "edit" || ev.ToolName == "write") {
		target := ""
		if path, ok := ev.Input["path"].(string); ok {
			target = workflow.ResolveInput(e.host.Cwd(), strings.TrimPrefix(path, "@"))
		}
		if strings.HasPrefix(target, e.store.RunDir(marker.ID)+"/") {
			return nil, nil
		}
		return &workflow.Block{Block: true, Reason: workflow.ErrExecuteDirectWrite}, nil
	}
	if marker.Stage == workflow.StageExecute || ev.ToolName == ToolWorkflowHandoff || ev.ToolName == ToolWorkflowControl {
		return nil, nil
	}
	if slices.Contains(ResearchListTools, ev.ToolName) {
		path := ""
		if value, present := ev.Input["path"]; present {
			text, ok := value.(string)
			if !ok {
				return e.preExecuteBlock(marker, ev.ToolName), nil
			}
			path = text
		}
		if marker.Stage == workflow.StageResearch {
			if reason := e.store.StageListProblem(e.host.Cwd(), marker, ev.ToolName, path); reason != "" {
				return &workflow.Block{Block: true, Reason: e.refusal(marker, ev.ToolName, reason)}, nil
			}
			return nil, nil
		}
		cwd := e.host.Cwd()
		if reason := e.store.StageReadProblem(cwd, marker, path); reason != "" {
			return &workflow.Block{Block: true, Reason: e.refusal(marker, ev.ToolName, reason)}, nil
		}
		return nil, nil
	}
	if marker.Stage == workflow.StageResearch && slices.Contains(ResearchWebTools, ev.ToolName) {
		return nil, nil
	}
	if ev.ToolName == "read" {
		if path, ok := ev.Input["path"].(string); ok {
			if reason := e.store.StageReadProblem(e.host.Cwd(), marker, path); reason != "" {
				return &workflow.Block{Block: true, Reason: e.refusal(marker, ev.ToolName, reason)}, nil
			}
			return nil, nil
		}
	}
	return e.preExecuteBlock(marker, ev.ToolName), nil
}

func writesDesign(input map[string]any) bool {
	action, ok := input["action"].(string)
	return !ok || design.Writes(action)
}

func (e *Engine) adhocGate(ev ToolCallEvent) *workflow.Block {
	if ev.ToolName != "edit" && ev.ToolName != "write" {
		return nil
	}
	if !e.afterCompletedRun() {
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

func (e *Engine) nativeVirtual(ev ToolCallEvent) string {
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
func (e *Engine) recordImplementResult(id string, failed bool) (int, bool) {
	marker, live := e.liveMarker()
	if !live || marker.Stage != workflow.StageExecute || marker.ID != id {
		return 0, false
	}
	st, err := e.store.UpdateState(id, func(s *workflow.State) {
		if failed {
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

func (e *Engine) OnInput(ctx context.Context, ev InputEvent) InputResult {
	if ev.Source != SourceExtension {
		e.discover.ClearAwaiting()
		e.mu.Lock()
		e.adhoc = nil
		e.mu.Unlock()
	}
	return e.onInputSessions(ctx, ev)
}

func (e *Engine) onInputSessions(ctx context.Context, ev InputEvent) InputResult {
	host := e.host
	if _, live := e.syncSession(); live {
		return InputResult{}
	}
	if e.closedMarkerBlocksRouting() {
		return InputResult{}
	}
	if ev.Source == SourceExtension || ev.HasImages || e.hasQueued() || !host.IsIdle() || len(ev.Text) > workflow.HandoffBytes || !e.wantsWorkflow(ev.Text) {
		return InputResult{}
	}
	e.emitTransition(true, workflow.Stages[workflow.StageResearch].Label)
	e.setQueued(&queuedTask{Task: ev.Text, SessionID: host.SessionID()})
	e.host.Notify(specpkg.LevelInfo, workflow.NotifyAutoStartResearch)
	return InputResult{Action: InputHandled, SendAfter: dispatchSpec()}
}

func dispatchSpec() *specpkg.SendSpec {
	return &specpkg.SendSpec{Text: DispatchWorkflow, Opts: specpkg.SendOpts{ExpandTemplates: true}}
}

func (e *Engine) OnAgentSettled(ctx context.Context, ev SettledEvent) {
	e.fastWindowSettle(ctx)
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
		e.markFastSent(marker.ID)
		host.SendUserMessage(NextAuto, specpkg.SendOpts{ExpandTemplates: true})
		return
	}
	if aborted {
		return
	}
	saved, err := e.store.AssertActive(marker, session)
	if err != nil || saved.Outcome != "" {
		return
	}
	switch host.LastAssistantStop() {
	case StopReasonError, StopReasonAborted:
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
	wanted = append(wanted, codeTools...)
	wanted = append(wanted, ToolWorkflowCheck, ToolWorkflowEvidence)
	available := host.All()
	next := uniqueTools(append(wanted, ToolWorkflowHandoff, ToolWorkflowControl))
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

func (e *Engine) afterCompletedRun() bool {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return false
	}
	if _, live := e.liveMarker(); live {
		return false
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		return false
	}
	return saved.Completed && !saved.Cancelled && !saved.Escalated
}

func (e *Engine) wantsWorkflow(text string) bool {
	verbs := e.currentPreset().IntentVerbs
	return workflow.ShouldStartWorkflowWith(text, verbs) || (e.afterCompletedRun() && workflow.ShouldStartFollowUpWith(text, verbs))
}

func (e *Engine) startStage(ctx context.Context, marker specpkg.Marker, carry workflow.State) (bool, error) {
	data, err := json.Marshal(specpkg.Marker{ID: marker.ID, Stage: marker.Stage, Primary: e.host.Current()})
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
	var deferred string
	var context *string
	if mine != nil {
		deferred = mine.Task
		entry = mine.Stage
		context = mine.Context
	}
	e.clearQueued()
	task := strings.TrimSpace(args)
	if task == "" {
		task = deferred
	}
	if task == "" || len(task) > workflow.HandoffBytes {
		host.Notify(specpkg.LevelWarning, workflow.NotifyUsageWorkflow)
		return nil
	}
	if _, live := e.liveMarker(); live {
		host.Notify(specpkg.LevelWarning, workflow.NotifyStageStillRunning)
		return nil
	}
	if err := host.WaitForIdle(ctx); err != nil {
		return err
	}
	seed := task
	if context != nil {
		seed = *context
	}
	e.emitTransition(true, workflow.Stages[entry].Label)
	id, root, err := e.store.CreateRun(workflow.CreateRunOpts{Cwd: host.Cwd(), Task: task, Context: seed, Stage: entry})
	if err == nil && entry > 0 {
		err = e.storeBrief(root, seed)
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
	path, _, err := e.store.ReadHandoff(marker.ID, marker.Stage)
	if err != nil {
		return err
	}
	recoveries := saved.Recoveries
	step := workflow.PlanTransition(marker.Stage, saved.Outcome, recoveries, !auto && saved.Escalated)
	switch step.Kind {
	case workflow.TransitionFinish:
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Completed = true; st.Escalated = false }); err != nil {
			return err
		}
		e.endTransition()
		host.SetStatus(workflow.StatusKey, workflow.StatusComplete(marker.ID))
		host.Notify(specpkg.LevelInfo, fmt.Sprintf(NotifyCompleteFmt, path))
		return nil
	case workflow.TransitionEscalate:
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Escalated = true }); err != nil {
			return err
		}
		e.endTransition()
		host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyEscalatedFmt, workflow.MaxRecoveries, path))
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
			if tuned, samples := e.fastTunedConfig(); samples > 0 {
				carry.FastYellowTokens = int64(tuned.YellowTokens)
				carry.FastRedTokens = int64(tuned.RedTokens)
				carry.FastYellowTurns = tuned.YellowTurns
				carry.FastRedTurns = tuned.RedTurns
				carry.FastTuneSamples = samples
			}
			e.captureFastBaseline(ctx, marker.ID)
		}
		_, err := e.startStage(ctx, specpkg.Marker{ID: marker.ID, Stage: step.Stage}, carry)
		return err
	}
}

func (e *Engine) cmdWorkflowPause() error {
	host := e.host
	marker, ok := workflow.StageMarker(host)
	if !ok {
		host.Notify(specpkg.LevelWarning, workflow.NotifyNoStageInSession)
		return nil
	}
	err := func() error {
		if _, err := e.store.AssertActive(marker, host.SessionID()); err != nil {
			return err
		}
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Paused = true }); err != nil {
			return err
		}
		host.SetStatus(workflow.StatusKey, workflow.StatusPausing(marker.ID, marker.Stage))
		host.Notify(specpkg.LevelInfo, fmt.Sprintf(NotifyWillPauseFmt, workflow.Stages[marker.Stage].Label))
		return nil
	}()
	if err != nil {
		host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotPauseFmt, err))
	}
	return nil
}

func (e *Engine) cmdWorkflowContinue(ctx context.Context) error {
	host := e.host
	marker, ok := workflow.StageMarker(host)
	if !ok {
		host.Notify(specpkg.LevelWarning, workflow.NotifyNoStageInSession)
		return nil
	}
	err := func() error {
		if _, err := e.store.AssertActive(marker, host.SessionID()); err != nil {
			return err
		}
		saved, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Paused = false })
		if err != nil {
			return err
		}
		e.activateStage(marker)
		if saved.Outcome != "" {
			e.transition(ctx, marker, false)
			return nil
		}
		host.Notify(specpkg.LevelInfo, fmt.Sprintf(NotifyResumedFmt, workflow.Stages[marker.Stage].Label))
		return nil
	}()
	if err != nil {
		host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotContinueFmt, err))
	}
	return nil
}

func (e *Engine) cmdWorkflowOverride(args string) error {
	host := e.host
	marker, ok := workflow.StageMarker(host)
	text := strings.TrimSpace(args)
	if !ok || text == "" || len(text) > workflow.HandoffBytes {
		host.Notify(specpkg.LevelWarning, workflow.NotifyUsageOverride)
		return nil
	}
	err := func() error {
		if _, err := e.store.AssertActive(marker, host.SessionID()); err != nil {
			return err
		}
		if _, err := e.store.AppendNote(marker.ID, "overrides.md", fmt.Sprintf(OverrideNoteFmt, workflow.Stages[marker.Stage].Label, text)); err != nil {
			return err
		}
		if !host.IsIdle() {
			host.SendUserMessage(fmt.Sprintf(SteerOverride, text), specpkg.SendOpts{DeliverAs: DeliverAsSteer})
		}
		host.Notify(specpkg.LevelInfo, workflow.NotifyOverrideRecorded)
		return nil
	}()
	if err != nil {
		host.Notify(specpkg.LevelWarning, fmt.Sprintf(NotifyCannotRecordFmt, err))
	}
	return nil
}

type startParams struct {
	Task    string  `json:"task"`
	Stage   *string `json:"stage"`
	Context *string `json:"context"`
}

func (e *Engine) workflowStart(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var p startParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return ToolResult{}, err
	}
	host := e.host
	if _, live := e.liveMarker(); live {
		return ToolResult{}, errors.New(ErrStageAlreadyActive)
	}
	if e.hasQueued() {
		return ToolResult{}, errors.New(ErrWorkflowQueued)
	}
	brief := strings.TrimSpace(p.Task)
	if brief == "" || len(brief) > workflow.HandoffBytes {
		return ToolResult{}, errors.New(ErrTaskInvalid)
	}
	entry := 0
	if p.Stage != nil && *p.Stage != "" {
		idx, ok := workflow.StageIndex(workflow.NormalizeEnum(*p.Stage, e.currentPreset().LenientArgs))
		if !ok {
			return ToolResult{}, fmt.Errorf(ErrInvalidStageFmt, *p.Stage)
		}
		entry = idx
	}
	var context *string
	if p.Context != nil {
		trimmed := strings.TrimSpace(*p.Context)
		context = &trimmed
	}
	if entry > 0 && (context == nil || *context == "") {
		return ToolResult{}, fmt.Errorf(NeedsContextFmt, workflow.Stages[entry].Label)
	}
	text := fmt.Sprintf(OpeningSessionFmt, workflow.Stages[entry].Label)
	if !e.inGit(ctx, host.Cwd()) {
		if entry == workflow.StageExecute {
			return ToolResult{}, errors.New(ErrNoGitHead)
		}
		text += "\n\n" + NoteExecuteNeedsGit
	}
	e.emitTransition(true, workflow.Stages[entry].Label)
	e.setQueued(&queuedTask{Task: brief, SessionID: host.SessionID(), Stage: entry, Context: context})
	return ToolResult{Text: text, Terminate: true}, nil
}

type controlParams struct {
	Action string  `json:"action"`
	Stage  *string `json:"stage"`
	Brief  *string `json:"brief"`
}

func (e *Engine) workflowControl(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var p controlParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return ToolResult{}, err
	}
	host := e.host
	marker, live := e.liveMarker()
	if !live {
		return ToolResult{}, errors.New(ErrNoActiveStage)
	}
	session := host.SessionID()
	reply := func(text string, terminate bool) (ToolResult, error) {
		return ToolResult{Text: text, Terminate: terminate}, nil
	}
	lenient := e.stagePreset(marker).LenientArgs
	switch workflow.NormalizeEnum(p.Action, lenient) {
	case "pause":
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Paused = true }); err != nil {
			return ToolResult{}, err
		}
		return reply(fmt.Sprintf(ReplyPausingFmt, workflow.Stages[marker.Stage].Label), false)
	case "resume":
		saved, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Paused = false })
		if err != nil {
			return ToolResult{}, err
		}
		if saved.Outcome != "" {
			e.emitTransition(true, transitionLabel(marker.Stage, saved))
			e.setHandoffReady(session)
			return reply(ReplyResumingNow, true)
		}
		return reply(ReplyResumed, false)
	case "stop":
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Completed = true; st.Cancelled = true }); err != nil {
			return ToolResult{}, err
		}
		e.releaseStage(marker)
		return reply(ReplyStopped, false)
	}
	if p.Stage == nil || *p.Stage == "" {
		return ToolResult{}, errors.New(workflow.ErrJumpNeedsTarget)
	}
	target, ok := workflow.StageIndex(workflow.NormalizeEnum(*p.Stage, lenient))
	if !ok {
		return ToolResult{}, fmt.Errorf(ErrInvalidStageFmt, *p.Stage)
	}
	if problem := workflow.JumpProblem(marker.Stage, target, p.Brief); problem != "" {
		return ToolResult{}, errors.New(problem)
	}
	if marker.Stage == workflow.StageExecute {
		if saved, err := e.store.ReadState(marker.ID); err == nil && saved.Fast {
			brief := ""
			if p.Brief != nil {
				brief = strings.TrimSpace(*p.Brief)
			}
			e.writeFastStopReport(ctx, marker, saved, target, brief, true)
		}
	}
	if err := e.jumpLocked(marker, target, p.Brief); err != nil {
		return ToolResult{}, err
	}
	e.emitTransition(true, workflow.Stages[target].Label)
	e.setHandoffReady(session)
	return reply(fmt.Sprintf(ReplySwitchingFmt, workflow.Stages[target].Label), true)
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
		if _, err := e.store.AppendNote(marker.ID, "overrides.md", fmt.Sprintf(RedoNoteFmt, workflow.Stages[target].Label, text)); err != nil {
			return err
		}
	}
	_, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Jump = &target })
	return err
}

type handoffParams struct {
	Markdown string `json:"markdown"`
	Outcome  string `json:"outcome"`
}

func (e *Engine) workflowHandoff(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var p handoffParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return ToolResult{}, err
	}
	host := e.host
	marker, ok := workflow.StageMarker(host)
	if !ok {
		return ToolResult{}, errors.New(ErrNoStageActive)
	}
	saved, err := e.store.AssertActive(marker, host.SessionID())
	if err != nil {
		return ToolResult{}, err
	}
	attempt := saved.Attempt
	outcome, ok := workflow.ParseOutcome(p.Outcome, e.stagePreset(marker).LenientArgs)
	if !ok {
		return ToolResult{}, errors.New(workflow.ErrOutcomeInvalid)
	}
	discover := e.store.HasWorkerReceipt(host, marker.ID, string(specpkg.Scout.Spec().Stage))
	implement := e.store.HasWorkerReceipt(host, marker.ID, string(specpkg.Implementer.Spec().Stage))
	if problem := workflow.HandoffProblem(marker.Stage, outcome, discover, implement, saved.ScoutFailures >= workflow.MaxScoutFailures); problem != "" {
		return ToolResult{}, errors.New(problem)
	}
	if problem := workflow.FastProblem(marker.Stage, outcome, saved, e.fastReturnLabel(saved)); problem != "" {
		return ToolResult{}, errors.New(problem)
	}
	path, violations, err := e.acceptHandoff(ctx, marker, outcome, p.Markdown)
	if err != nil {
		return ToolResult{}, err
	}
	if len(violations) > 0 {
		e.emit(EventOutputRejected, OutputRejectedData{Stage: stageName(marker.Stage), Violations: violationDetails(violations)})
		attempt := e.bumpHandoffReject(marker, attempt)
		if attempt >= handoffRejectCap {
			return ToolResult{}, ErrHandoffBudget
		}
		return ToolResult{Text: e.rejectionText(marker, violations, attempt, outcome), IsError: true}, nil
	}
	e.clearHandoffRejects(marker, attempt)
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Outcome = outcome }); err != nil {
		return ToolResult{}, err
	}
	e.emit(EventOutputAccepted, OutputAcceptedData{Stage: stageName(marker.Stage), Path: path, Outcome: string(outcome), Markdown: strings.TrimSpace(p.Markdown)})
	// The handoff ends this turn but the workflow keeps going, so open the
	// handover gap before the turn settles.
	saved.Outcome = outcome
	e.emitTransition(true, transitionLabel(marker.Stage, saved))
	e.recordMemoryObservation(marker, outcome, p.Markdown)
	e.emitFastBreakerComplete(marker, saved, outcome)
	e.setHandoffReady(host.SessionID())
	note := ""
	if schema, ok := specpkg.LookupSchema(stageID(marker.Stage)); ok {
		note = schema.Over(p.Markdown)
	}
	e.mu.Lock()
	e.overNote = note
	e.mu.Unlock()
	return ToolResult{Text: strings.TrimSpace(fmt.Sprintf(ReplyHandoffSavedFmt, path, outcome) + "\n" + note), Terminate: true}, nil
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
