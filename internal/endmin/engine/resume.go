package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type ResumeEvent struct {
	Reattached  bool
	Interrupted bool
}

func (e *Engine) OnResume(ctx context.Context, ev ResumeEvent) bool {
	e.resetRuntimeState()
	e.syncSession()
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return ev.Interrupted
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		e.host.Notify(ports.LevelWarning, fmt.Sprintf(NotifyResumeReadFmt, err))
		return false
	}
	if !workflow.ValidStage(saved.Stage) {
		e.host.Notify(ports.LevelWarning, fmt.Sprintf(NotifyResumeReadFmt, fmt.Sprintf("invalid stage %d", saved.Stage)))
		return false
	}
	if saved.Completed || saved.Cancelled || saved.Escalated {
		switch {
		case saved.Completed:
			e.host.SetStatus(workflow.StatusKey, workflow.StatusComplete(marker.ID))
		case saved.Cancelled:
			e.host.SetStatus(workflow.StatusKey, workflow.StatusClosed(marker.ID))
		default:
			e.host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		}
		return false
	}
	m2 := marker
	m2.Stage = saved.Stage
	same := ev.Reattached && saved.SessionID == e.host.SessionID()
	if !same && saved.Outcome == "" {
		e.host.Notify(ports.LevelInfo, fmt.Sprintf(NotifyResumeRestartFmt, workflow.Stages[m2.Stage].Label, m2.ID))
		if _, err := e.startStage(ctx, m2, carryState(saved)); err != nil {
			e.host.Notify(ports.LevelWarning, fmt.Sprintf(NotifyCouldNotStartFmt, err))
		}
		return false
	}
	if !same && saved.Outcome != "" {
		if err := e.rebindSession(m2.ID); err != nil {
			e.host.Notify(ports.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
			return false
		}
		if marker.Stage != saved.Stage {
			e.host.AppendEntry(workflow.MarkerType, m2)
		}
		if saved.Paused {
			e.host.SetStatus(workflow.StatusKey, workflow.StatusPausedAfter(m2.ID, m2.Stage))
			return false
		}
		e.transition(ctx, m2, true)
		return false
	}
	if same && saved.Outcome != "" && !saved.Paused {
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

func carryState(saved workflow.State) workflow.State {
	return workflow.State{
		Paused:           saved.Paused,
		Recoveries:       saved.Recoveries,
		Fast:             saved.Fast,
		FastYellowTokens: saved.FastYellowTokens,
		FastRedTokens:    saved.FastRedTokens,
		FastYellowTurns:  saved.FastYellowTurns,
		FastRedTurns:     saved.FastRedTurns,
		FastTuneSamples:  saved.FastTuneSamples,
		NoFast:           saved.NoFast,
	}
}
