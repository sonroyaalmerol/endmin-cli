package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/evidence"
)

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
		kickoff, err := e.store.Kickoff(marker.ID, marker.Stage, extra, e.workingInput(ctx, marker.ID))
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

func (e *Engine) transitionState(marker specpkg.Marker) workflow.State {
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		return workflow.State{Stage: marker.Stage}
	}
	return saved
}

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
	standing, err := e.store.WorkingContext(id, e.workingInput(ctx, id))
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

const (
	returnedNoteFmt   = "## %s: the %s workflow, called because %s\n\n%s\n"
	errRunOverFmt     = "run %s is over; there is nothing to carry on"
	notifyWaitingFmt  = "The %s stage of run %s waits for the %s workflow it called."
	notifyCarryingFmt = "The %s workflow ended; the %s stage of run %s carries on."
)

func (e *Engine) Suspend(_ context.Context, call adapter.Call) (string, error) {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return "", nil
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Waiting = call.Workflow
		st.Receipts = e.receipts(marker.ID)
	}); err != nil {
		return "", err
	}
	e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(notifyWaitingFmt, workflow.Stages[marker.Stage].Label, marker.ID, call.Workflow))
	return "", nil
}

func (e *Engine) Resume(ctx context.Context, ret adapter.Return) error {
	saved, err := e.store.ReadState(ret.RunID)
	if err != nil {
		return err
	}
	if saved.Completed || saved.Cancelled || !workflow.ValidStage(saved.Stage) {
		return fmt.Errorf(errRunOverFmt, ret.RunID)
	}
	label := workflow.Stages[saved.Stage].Label
	if result := ret.ResultText(); result != "" && ret.Call != nil {
		why := strings.TrimSpace(ret.Call.Why)
		if why == "" {
			why = "the run needed it"
		}
		if _, err := e.store.AppendNote(ret.RunID, workflow.ReturnedNote, fmt.Sprintf(returnedNoteFmt, label, ret.Call.Workflow, why, result)); err != nil {
			return err
		}
	}
	if ret.Result != nil {
		if err := e.keeper().AddTouched(ret.RunID, ret.Result.Changed); err != nil {
			return err
		}
		e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(notifyCarryingFmt, ret.Result.Workflow, label, ret.RunID))
	}
	saved, err = e.store.UpdateState(ret.RunID, func(st *workflow.State) { st.Waiting = "" })
	if err != nil {
		return err
	}
	cancelled, err := e.startStage(ctx, specpkg.Marker{ID: ret.RunID, Stage: saved.Stage}, resumeState(saved))
	if err == nil && cancelled {
		err = fmt.Errorf(NotifyNotStartedFmt, label, e.store.RunDir(ret.RunID))
	}
	return err
}
