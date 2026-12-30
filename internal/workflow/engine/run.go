package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/flow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/vfs"
)

func (e *Engine) openRun(ctx context.Context, task string, entry int, seed, prior string) error {
	host := e.host
	if err := host.WaitForIdle(ctx); err != nil {
		return err
	}
	e.EmitTransition(true, e.flow.Stages[entry].Label)
	id, root, err := e.store.CreateRun(workflow.CreateRunOpts{Cwd: host.Cwd(), Task: task, Context: seed, Stage: entry})
	if err == nil && entry > 0 {
		err = e.storeBrief(root, seed)
	}
	if err == nil && entry == 0 && strings.TrimSpace(prior) != "" {
		_, err = e.store.AppendNote(id, workflow.EarlierRunNote, prior)
	}
	if err != nil {
		e.endTransition()
		return err
	}
	cancelled, err := e.startStage(ctx, spec.Marker{ID: id, Stage: entry}, workflow.State{})
	if err != nil {
		return err
	}
	if cancelled {
		host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyNotStartedFmt, e.flow.Stages[entry].Label, root))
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
		idx, ok := e.flow.Index(workflow.NormalizeEnum(brief.Entry, true))
		if !ok {
			return fmt.Errorf(ErrInvalidStageFmt, brief.Entry)
		}
		entry = idx
	}
	if _, live := e.LiveMarker(); live {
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
			return fmt.Errorf(NeedsContextFmt, e.flow.Stages[entry].Label)
		}
	}
	if err := e.hooks.CanStart(ctx, entry); err != nil {
		return err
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
	done := adapter.Finished{Workflow: e.cfg.Name, RunID: id, Outcome: outcome, Report: report}
	e.hooks.Finished(&done)
	e.cfg.Finish(done)
}

func (e *Engine) cmdWorkflowBegin(ctx context.Context, args string) error {
	host := e.host
	marker, ok := e.marker()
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
					host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyInheritFailedFmt, primary.Provider, primary.ID))
					return nil
				}
			}
			if primary.Thinking != "" {
				host.SetThinking(primary.Thinking)
			}
		}
		current := host.Current()
		if current == nil {
			host.Notify(spec.LevelWarning, workflow.NotifyNoPrimaryModel)
			return nil
		}
		host.AppendEntry(workflow.StageStartedType, map[string]any{"id": marker.ID, "stage": marker.Stage})
		extra := append(e.kickoffExtra(current), e.hooks.Advice(marker)...)
		kickoff, err := e.store.Kickoff(marker.ID, marker.Stage, extra, e.hooks.WorkingInput(ctx, marker.ID))
		if err != nil {
			return err
		}
		host.SendUserMessage(kickoff, spec.SendOpts{})
		sent = true
		return nil
	}()
	if err != nil {
		host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCouldNotStartFmt, err))
	}
	if !sent {
		e.endTransition()
	}
	return nil
}

func (e *Engine) cmdWorkflowNext(ctx context.Context, args string) error {
	marker, ok := e.marker()
	if !ok {
		e.host.Notify(spec.LevelWarning, workflow.NotifyNoStageInSession)
		return nil
	}
	e.transition(ctx, marker, strings.TrimSpace(args) == "--auto")
	return nil
}

func (e *Engine) transition(ctx context.Context, marker spec.Marker, auto bool) {
	host := e.host
	e.announceTransition(ctx, marker)
	err := e.transitionLocked(ctx, marker, auto)
	if err != nil {
		e.endTransition()
		host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
	}
}

func (e *Engine) transitionState(marker spec.Marker) workflow.State {
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		return workflow.State{Stage: marker.Stage}
	}
	return saved
}

func (e *Engine) announceTransition(ctx context.Context, marker spec.Marker) {
	saved := e.transitionState(marker)
	e.EmitTransition(true, e.transitionLabel(marker.Stage, saved, e.recoveryProgressed(ctx, marker, saved)))
}

func (e *Engine) transitionLocked(ctx context.Context, marker spec.Marker, auto bool) (err error) {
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
	if saved.Jump != nil && e.flow.Valid(*saved.Jump) {
		host.Notify(spec.LevelInfo, fmt.Sprintf(NotifySwitchingFmt, e.flow.Stages[*saved.Jump].Label))
		return e.moveOn(ctx, marker, saved, "", workflow.Transition{Kind: workflow.TransitionJump, Stage: *saved.Jump}, workflow.State{Recoveries: saved.Recoveries})
	}
	if saved.Outcome == "" {
		return errors.New(workflow.ErrNoSavedHandoff)
	}
	if auto && saved.Paused {
		e.endTransition()
		host.SetStatus(workflow.StatusKey, workflow.StatusPausedAfter(marker.ID, e.flow.Label(marker.Stage)))
		host.Notify(spec.LevelInfo, fmt.Sprintf(NotifyPausedFmt, e.flow.Stages[marker.Stage].Label))
		return nil
	}
	run := e.flow.Run(e.store.RunDir(marker.ID), vfs.StoreFiles{Store: e.store})
	output, err := run.Load(spec.StageID(e.flow.StageName(marker.Stage)))
	if err != nil {
		return e.reopenStage(marker, err)
	}
	if _, err := run.Advance(spec.StageID(e.flow.StageName(marker.Stage)), spec.VerdictAccept); err != nil {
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
		tree := e.hooks.Tree(ctx, marker.ID)
		updated, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
			progressed = AddTrail(st, trailRecover, tree)
		})
		if err != nil {
			return err
		}
		saved = updated
	}
	step := Route(e.flow, e.hooks, marker.Stage, saved, progressed, !auto && saved.Escalated)
	switch step.Kind {
	case workflow.TransitionFinish:
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Completed = true; st.Escalated = false }); err != nil {
			return err
		}
		e.endTransition()
		host.SetStatus(workflow.StatusKey, workflow.StatusComplete(marker.ID))
		host.Notify(spec.LevelInfo, fmt.Sprintf(NotifyCompleteFmt, path))
		e.hooks.Finishing(ctx, marker, saved, output.Markdown)
		e.finish(marker.ID, adapter.OutcomeDone)
		return nil
	case workflow.TransitionEscalate:
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Escalated = true }); err != nil {
			return err
		}
		e.endTransition()
		host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		text := e.hooks.EscalatedText(saved, path)
		if text == "" {
			text = fmt.Sprintf(NotifyEscalatedFmt, path)
		}
		host.Notify(spec.LevelWarning, text)
		return nil
	case workflow.TransitionRecover:
		if err := e.writeRecovery(ctx, marker.ID, recoveries+1, path, saved); err != nil {
			return err
		}
		e.Emit(EventRecovery, RecoveryData{Stage: e.flow.StageName(marker.Stage), Pass: recoveries + 1})
		host.Notify(spec.LevelInfo, fmt.Sprintf(NotifyRecoveryFmt, e.flow.Stages[marker.Stage].Label, recoveries+1, e.flow.Stages[e.flow.RecoveryStage()].Label))
		step.Stage = e.flow.RecoveryStage()
		return e.moveOn(ctx, marker, saved, output.Markdown, step, workflow.State{Paused: saved.Paused, Recoveries: recoveries + 1})
	default:
		return e.moveOn(ctx, marker, saved, output.Markdown, step, workflow.State{Paused: saved.Paused, Recoveries: recoveries})
	}
}

// moveOn opens the stage of step, with what the run carries over to it.
func (e *Engine) moveOn(ctx context.Context, marker spec.Marker, saved workflow.State, markdown string, step workflow.Transition, carry workflow.State) error {
	carry.Trails = recoverTrails(saved.Trails)
	if before := e.flow.Prior(step.Stage); step.Kind == workflow.TransitionAdvance && before != marker.Stage {
		// The stages in between are skipped, and the next one starts from the
		// handoff of the last of them.
		if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, before), []byte(strings.TrimSpace(markdown)+"\n"), 0o600); err != nil {
			return err
		}
	}
	e.hooks.Carry(ctx, marker, saved, step, &carry)
	_, err := e.startStage(ctx, spec.Marker{ID: marker.ID, Stage: step.Stage}, carry)
	return err
}

// Route is where a saved handoff goes.
func Route(def *flow.Definition, hooks Hooks, stage int, saved workflow.State, progressed, override bool) workflow.Transition {
	step := workflow.PlanTransition(def, stage, saved.Outcome, progressed, override)
	if step.Kind == workflow.TransitionRecover && !override && hooks.Escalates(stage, saved) {
		return workflow.Transition{Kind: workflow.TransitionEscalate}
	}
	return step
}

func (e *Engine) writeRecovery(ctx context.Context, id string, num int, handoff string, saved workflow.State) error {
	note, err := e.store.CopyRecovery(id, num, handoff)
	if err != nil {
		return err
	}
	return e.store.AppendFile(note, []byte(e.hooks.RecoveryRecord(ctx, id, saved)), 0o600)
}

// transitionLabel names the stage a saved handoff moves toward, so a front end
// can say what it is waiting for while the handover runs. It falls back to the
// current stage when the transition does not open a new one.
func (e *Engine) transitionLabel(stage int, saved workflow.State, progressed bool) string {
	if !e.flow.Valid(stage) {
		return ""
	}
	switch step := Route(e.flow, e.hooks, stage, saved, progressed, false); step.Kind {
	case workflow.TransitionAdvance:
		stage = step.Stage
	case workflow.TransitionRecover:
		stage = e.flow.RecoveryStage()
	}
	return e.flow.Stages[stage].Label
}
