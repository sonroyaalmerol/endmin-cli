package coding

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// A run that calls another workflow waits for it with its stage open: the
// stage's session ends, and a new one takes the stage on from the run's store
// and the returned note once the call ended, as after a restart.

const (
	returnedNoteFmt   = "## %s: the %s workflow, called because %s\n\n%s\n"
	errRunOverFmt     = "run %s is over; there is nothing to carry on"
	notifyWaitingFmt  = "The %s stage of run %s waits for the %s workflow it called."
	notifyCarryingFmt = "The %s workflow ended; the %s stage of run %s carries on."
)

// Suspend marks the stage's run as waiting for call, so the end of the turn
// is not taken for a stage that stopped without its handoff.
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

// Resume opens the stage the run waited in again, with how the call ended
// in the returned note and the files it changed counted as the run's own.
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
		if err := e.addTouched(ret.RunID, ret.Result.Changed); err != nil {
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

// addTouched counts files a called workflow changed as the run's own, so
// they are committed with it and taken back with it. A run that has not
// reached Execute has no touched note, and Execute counts what it finds.
func (e *Engine) addTouched(run string, files []string) error {
	touched := e.touched(run)
	if touched == nil || len(files) == 0 {
		return nil
	}
	for _, file := range files {
		touched[file] = true
	}
	var lines base.TextBuffer
	for _, file := range slices.Sorted(maps.Keys(touched)) {
		lines.Addf("%s\n", file)
	}
	_, err := e.store.WriteNote(run, touchedNote, lines.String())
	return err
}
