package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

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
	e.host.Notify(spec.LevelInfo, fmt.Sprintf(notifyWaitingFmt, e.flow.Stages[marker.Stage].Label, marker.ID, call.Workflow))
	return "", nil
}

func (e *Engine) Resume(ctx context.Context, ret adapter.Return) error {
	saved, err := e.store.ReadState(ret.RunID)
	if err != nil {
		return err
	}
	if saved.Completed || saved.Cancelled || !e.flow.Valid(saved.Stage) {
		return fmt.Errorf(errRunOverFmt, ret.RunID)
	}
	label := e.flow.Stages[saved.Stage].Label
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
		if err := e.hooks.Returned(ret.RunID, ret.Result.Changed); err != nil {
			return err
		}
		e.host.Notify(spec.LevelInfo, fmt.Sprintf(notifyCarryingFmt, ret.Result.Workflow, label, ret.RunID))
	}
	saved, err = e.store.UpdateState(ret.RunID, func(st *workflow.State) { st.Waiting = "" })
	if err != nil {
		return err
	}
	cancelled, err := e.startStage(ctx, spec.Marker{ID: ret.RunID, Stage: saved.Stage}, resumeState(saved))
	if err == nil && cancelled {
		err = fmt.Errorf(NotifyNotStartedFmt, label, e.store.RunDir(ret.RunID))
	}
	return err
}

// RestoresSession says the run's store is what a lost session is carried on
// from: OnResume starts the stage again, or moves on from its saved outcome.
func (e *Engine) RestoresSession() bool { return true }

// RestartsOnResume says a run resumed without its agent session starts its
// stage again in a new one, so the host need not open a session before.
func (e *Engine) RestartsOnResume() bool {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return false
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil || !e.flow.Valid(saved.Stage) {
		return false
	}
	return !saved.Completed && !saved.Cancelled && !saved.Escalated && saved.Outcome == "" && !e.pendingJump(saved)
}

func (e *Engine) OnResume(ctx context.Context, ev adapter.ResumeEvent) bool {
	e.resetRuntimeState()
	e.syncSession()
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return ev.Interrupted
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyResumeReadFmt, err))
		return false
	}
	if !e.flow.Valid(saved.Stage) {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyResumeReadFmt, fmt.Sprintf("invalid stage %d", saved.Stage)))
		return false
	}
	if saved.Waiting != "" {
		// The host carries a run that waited for a call on with Resume.
		return false
	}
	if saved.Completed || saved.Cancelled || saved.Escalated {
		switch {
		case saved.Completed:
			e.host.SetStatus(workflow.StatusKey, workflow.StatusComplete(marker.ID))
		case saved.Cancelled:
			e.host.SetStatus(workflow.StatusKey, workflow.StatusClosed(marker.ID))
		default:
			if marker.Stage == saved.Stage && saved.SessionID != e.host.SessionID() && e.host.SessionID() != "" {
				if err := e.rebindSession(marker.ID); err != nil {
					e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
					return false
				}
				e.activateStage(marker)
			}
			e.host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		}
		return false
	}
	if !ev.Reattached {
		saved, err = e.hooks.Restore(ctx, marker.ID, saved)
		if err != nil {
			e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyResumeReadFmt, err))
			return false
		}
	}
	m2 := marker
	m2.Stage = saved.Stage
	same := ev.Reattached && saved.SessionID == e.host.SessionID()
	moving := saved.Outcome != "" || e.pendingJump(saved)
	if !same && !moving {
		e.host.Notify(spec.LevelInfo, fmt.Sprintf(NotifyResumeRestartFmt, e.flow.Stages[m2.Stage].Label, m2.ID))
		// There is no live session to inherit from. The saved model may
		// have been a temporary fallback. NewSession already applies the
		// current pool and any explicit pin.
		if _, err := e.openStage(ctx, m2, resumeState(saved), nil); err != nil {
			e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCouldNotStartFmt, err))
		}
		return false
	}
	if !same {
		if err := e.rebindSession(m2.ID); err != nil {
			e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
			return false
		}
		if marker.Stage != saved.Stage {
			e.host.AppendEntry(workflow.MarkerType, m2)
		}
		if saved.Paused && !e.pendingJump(saved) {
			e.host.SetStatus(workflow.StatusKey, workflow.StatusPausedAfter(m2.ID, e.flow.Label(m2.Stage)))
			return false
		}
		e.transition(ctx, m2, true)
		return false
	}
	if moving && (!saved.Paused || e.pendingJump(saved)) {
		e.transition(ctx, m2, true)
		return false
	}
	return ev.Interrupted
}

func (e *Engine) rebindSession(id string) error {
	release, err := e.store.AcquireAdvanceLock(id)
	if err != nil {
		return err
	}
	_, updateErr := e.store.UpdateState(id, func(st *workflow.State) {
		st.SessionID = e.host.SessionID()
	})
	return errors.Join(updateErr, release())
}

// resumeState is what a stage opened again in a new session keeps: all its
// progress, without what only the session that ended could act on.
func resumeState(saved workflow.State) workflow.State {
	saved.Waiting, saved.Outcome, saved.Jump = "", "", nil
	saved.Escalated, saved.FastTripped, saved.FastSent = false, false, false
	saved.FastContext = 0
	return saved
}

// pendingJump says the run left its stage before the move was made.
func (e *Engine) pendingJump(saved workflow.State) bool {
	return saved.Jump != nil && e.flow.Valid(*saved.Jump)
}
