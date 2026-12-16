package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// The slash commands about what the models changed.
const (
	CmdUndo    = "undo"
	CmdRedo    = "redo"
	CmdChanges = "changes"
)

const (
	undoTitleFmt    = "Undo what was changed for “%s” (%s)?\n\n%s"
	redoTitleFmt    = "Bring back what was undone for “%s” (%s)?\n\n%s"
	undoYes         = "Undo these changes"
	redoYes         = "Bring them back"
	changesNo       = "Leave the files as they are"
	keptFmt         = "\n\nLeft alone, as they changed since:\n%s"
	allKeptFmt      = "Every file changed since, so there is nothing to put back safely:\n%s"
	nothingUndo     = "There are no changes to undo in this project."
	nothingRedo     = "There is nothing to bring back: nothing was undone, or files were changed since."
	nothingChanges  = "No changes by a model are recorded in this project."
	noRepositoryFmt = "/%s needs the project to be in a Git repository."
	undoBusyFmt     = "/%s waits until the files are at rest: stop the turn first, or let it finish."
	undoChangedFmt  = "A file changed while the question was open, so nothing was done. Run /%s again. (%w)"
	undoNoteFmt     = "[The user ran /%s, which %s these files: %s. Read them again before you rely on what you know of them, and do not repeat undone work unless asked.]\n\n"

	shownChanges   = 12
	requestClip    = 60
	finishTimeout  = time.Minute
	snapshotNotice = 3 * time.Second
)

// request is what the user last asked for.
type request struct{ id, text string }

func (h *Host) setRequest(text string) { h.lastRequest.Store(&request{id: h.NewID(), text: text}) }

// changeLog records what each turn changes in the project, for /undo. A turn
// starts without waiting for the snapshot; the first call that may change a
// file does.
type changeLog struct {
	mu   sync.Mutex
	turn *turnChanges

	// asking is set while a question about changes is on screen.
	asking sync.Mutex
	// note tells the model at its next turn what the user undid.
	note string
}

type turnChanges struct {
	edit   snapshots.Edit
	ready  chan struct{}
	repo   *snapshots.Repo // nil when the project cannot be recorded
	before string
	used   bool
}

func mayChangeFiles(tool string) bool {
	switch tool {
	case llm.EditFileToolName, llm.WriteToolName, llm.BashToolName, llm.GoCheckToolName,
		coding.ToolImplementWorkerName, coding.ToolRefineWorkerName, coding.ToolWorkflowCheck:
		return true
	}
	return false
}

// beginChanges starts the snapshot a turn is compared with.
func (h *Host) beginChanges(ctx context.Context) {
	// A workflow without file tools, such as ops, changes no project.
	if !h.toolKnown(llm.EditToolName) {
		return
	}
	turn := &turnChanges{edit: snapshots.Edit{Request: h.SessionID(), At: time.Now()}, ready: make(chan struct{})}
	if asked := h.lastRequest.Load(); asked != nil {
		turn.edit.Request, turn.edit.Text = asked.id, base.Clip(asked.text, 200)
	}
	if !h.spawn(func() {
		defer close(turn.ready)
		repo, err := snapshots.Open(ctx, h.opts.AgentDir, h.opts.Cwd, h.opts.Env)
		if err == nil {
			turn.before, err = repo.Take(ctx)
		}
		if err != nil {
			if !errors.Is(err, snapshots.ErrNoRepository) && ctx.Err() == nil {
				h.log.Warn("undo: record the project", "error", err)
			}
			return
		}
		turn.repo = repo
	}) {
		return
	}
	h.changes.mu.Lock()
	h.changes.turn = turn
	h.changes.mu.Unlock()
}

// beforeChange waits until the files as they were are recorded.
func (h *Host) beforeChange(ctx context.Context) {
	h.changes.mu.Lock()
	turn := h.changes.turn
	if turn != nil {
		turn.used = true
	}
	h.changes.mu.Unlock()
	if turn == nil {
		return
	}
	notice := time.NewTimer(snapshotNotice)
	defer notice.Stop()
	for {
		select {
		case <-turn.ready:
			return
		case <-notice.C:
			h.Notify(LevelInfo, "Recording the project's files for /"+CmdUndo+"; only the first time takes this long.")
		case <-ctx.Done():
			return
		}
	}
}

// finishChanges records what the turn changed, if it may have.
func (h *Host) finishChanges(ctx context.Context) {
	h.changes.mu.Lock()
	turn := h.changes.turn
	h.changes.turn = nil
	used := turn != nil && turn.used
	h.changes.mu.Unlock()
	if !used {
		return
	}
	// A turn that was cancelled changed files as well.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	select {
	case <-turn.ready:
	case <-ctx.Done():
		return
	}
	if turn.repo == nil {
		return
	}
	after, err := turn.repo.Take(ctx)
	if err == nil {
		_, err = turn.repo.Record(ctx, turn.before, after, turn.edit)
	}
	if err != nil {
		h.log.Warn("undo: record the changes of a turn", "error", err)
	}
}

// nativeTools says whether the session's agent has tools of its own, which
// change files without asking the harness.
func (h *Host) nativeTools() bool {
	return strings.HasPrefix(h.activeRuntime().runtimeKey(), "acp")
}

// takeUndoNote is what to tell the model before its next prompt.
func (h *Host) takeUndoNote() string {
	h.changes.mu.Lock()
	defer h.changes.mu.Unlock()
	note := h.changes.note
	h.changes.note = ""
	return note
}

// requestChange answers /undo, /redo and /changes beside the queue loop, so
// the question does not hold it up. A second one while it is open is ignored.
func (h *Host) requestChange(name string) {
	h.spawn(func() {
		if !h.changes.asking.TryLock() {
			return
		}
		defer h.changes.asking.Unlock()
		err := h.answerChange(h.driverCtx, name)
		switch {
		case errors.Is(err, snapshots.ErrNoRepository):
			h.Notify(LevelWarning, fmt.Sprintf(noRepositoryFmt, name))
		case err != nil && h.driverCtx.Err() == nil:
			h.emitError(h.SessionID(), err.Error())
		}
	})
}

func (h *Host) answerChange(ctx context.Context, name string) error {
	repo, err := snapshots.Open(ctx, h.opts.AgentDir, h.opts.Cwd, h.opts.Env)
	if err != nil {
		return err
	}
	if name == CmdChanges {
		edit, diff, err := repo.Diff(ctx)
		if errors.Is(err, snapshots.ErrNothing) {
			h.Notify(LevelInfo, nothingChanges)
			return nil
		}
		if err != nil {
			return err
		}
		h.Editor(ctx, "Changes for "+requestName(edit), diff)
		return nil
	}
	if h.queue.busy() || h.jobs.pending() != nil {
		h.Notify(LevelWarning, fmt.Sprintf(undoBusyFmt, name))
		return nil
	}
	plan, err := h.askChange(ctx, repo, name)
	if err != nil || plan == nil {
		return err
	}
	// Between turns, so that no model works on the files meanwhile.
	h.enqueue(queueItem{do: func(ctx context.Context) error {
		if err := repo.Apply(ctx, *plan); err != nil {
			return fmt.Errorf(undoChangedFmt, name, err)
		}
		h.changed(name, plan)
		return nil
	}})
	return nil
}

// askChange plans the undo or redo and has the user agree to it; nil when
// there is nothing to do or they do not.
func (h *Host) askChange(ctx context.Context, repo *snapshots.Repo, name string) (*snapshots.Plan, error) {
	planned, titleFmt, yes, nothing := repo.Undo, undoTitleFmt, undoYes, nothingUndo
	if name == CmdRedo {
		planned, titleFmt, yes, nothing = repo.Redo, redoTitleFmt, redoYes, nothingRedo
	}
	plan, err := planned(ctx)
	if errors.Is(err, snapshots.ErrNothing) {
		h.Notify(LevelInfo, nothing)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(plan.Changes) == 0 && len(plan.Kept) > 0 {
		h.Notify(LevelWarning, fmt.Sprintf(allKeptFmt, listed(plan.Kept)))
		return nil, nil
	}
	if !h.HasUI() || len(plan.Changes) == 0 {
		return &plan, nil
	}
	lines := describeChanges(plan.Changes)
	title := fmt.Sprintf(titleFmt, requestName(plan.Edit), ago(time.Since(plan.Edit.At)), listed(lines))
	if len(plan.Kept) > 0 {
		title += fmt.Sprintf(keptFmt, listed(plan.Kept))
	}
	answer, ok := h.Select(ctx, title, []string{yes, changesNo})
	if !ok || answer != yes {
		return nil, nil
	}
	return &plan, nil
}

// changed tells the user, and at its next turn the model, what was done.
func (h *Host) changed(name string, plan *snapshots.Plan) {
	paths := make([]string, len(plan.Changes))
	for i, change := range plan.Changes {
		paths[i] = change.Path
	}
	done, again, what := "Undid the changes to", CmdRedo, "put back"
	if name == CmdRedo {
		done, again, what = "Brought back the changes to", CmdUndo, "changed again"
	}
	h.Notify("success", fmt.Sprintf("%s %s. /%s reverses this.", done, countFiles(len(paths)), again))
	if len(paths) == 0 {
		return
	}
	if len(paths) > shownChanges {
		paths = append(slices.Clone(paths[:shownChanges]), fmt.Sprintf("and %d more", len(paths)-shownChanges))
	}
	h.changes.mu.Lock()
	h.changes.note += fmt.Sprintf(undoNoteFmt, name, what, strings.Join(paths, ", "))
	h.changes.mu.Unlock()
}

func requestName(edit snapshots.Edit) string {
	if edit.Text == "" {
		return "the last turn"
	}
	return base.Clip(edit.Text, requestClip)
}

// describeChanges describes changes as the files will change, one per line.
func describeChanges(changes []snapshots.Change) []string {
	lines := make([]string, len(changes))
	for i, change := range changes {
		switch {
		case change.Status == 'A':
			lines[i] = "  restore  " + change.Path
		case change.Status == 'D':
			lines[i] = "  delete   " + change.Path
		case change.Binary:
			lines[i] = "  change   " + change.Path
		default:
			lines[i] = fmt.Sprintf("  change   %s  +%d −%d", change.Path, change.Added, change.Removed)
		}
	}
	return lines
}

func listed(lines []string) string {
	if len(lines) <= shownChanges {
		return strings.Join(lines, "\n")
	}
	return fmt.Sprintf("%s\n  … and %d more", strings.Join(lines[:shownChanges], "\n"), len(lines)-shownChanges)
}

func countFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}
