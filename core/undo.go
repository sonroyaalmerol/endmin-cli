package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// The slash commands about what the models changed.
const (
	CmdUndo    = "undo"
	CmdRedo    = "redo"
	CmdChanges = "changes"
)

// changeWords are what /undo and /redo say.
type changeWords struct {
	title, files, commits, both, empty, nothing string
}

var (
	undoWords = changeWords{
		title:   "Undo what was changed for “%s” (%s)?",
		files:   "Undo the changes to the files",
		commits: "Take back the commits, and keep the files as they are",
		both:    "Undo the changes to the files and the commits",
		empty:   "None of it can be put back safely.",
		nothing: "There are no changes to undo in this project.",
	}
	redoWords = changeWords{
		title:   "Bring back what was undone for “%s” (%s)?",
		files:   "Bring back the changes to the files",
		commits: "Bring back the commits",
		both:    "Bring back the changes to the files and the commits",
		empty:   "None of it can be brought back safely.",
		nothing: "There is nothing to bring back: nothing was undone, or a model changed files since.",
	}
)

const (
	changesNo      = "Leave everything as it is"
	changesSkip    = "Skip it, so that the next time goes one message further"
	nothingChanges = "No changes by a model are recorded in this project."
	notRecordedFmt = "/%s: the project's files could not be recorded; the log says why"
	undoBusyFmt    = "/%s waits until the files are at rest: stop the turn first, or let it finish."
	undoChangedFmt = "a file changed while the question was open, so nothing was done; run /%s again (%w)"
	undoNoteFmt    = "[The user ran /%s, which %s. Read the files again before you rely on what you know of them, and do not repeat undone work unless asked.]\n\n"

	shownChanges   = 12
	requestClip    = 60
	finishTimeout  = time.Minute
	snapshotNotice = 3 * time.Second
)

// request is what the user last asked for.
type request struct{ id, text string }

func (h *Host) setRequest(text string) {
	h.lastRequest.Store(&request{id: h.NewID(), text: text})
	h.listener.Hear(text)
}

// changeLog records what models change, for /undo.
type changeLog struct {
	open      sync.Once
	workspace *snapshots.Workspace // nil when it cannot be recorded
	prepare   sync.Once
	// prepared is closed once the first snapshot is taken; nil before it is
	// begun.
	prepared atomic.Pointer[chan struct{}]

	// asking is held while a question about changes is on screen.
	asking sync.Mutex
}

// recorded is the session's workspace as /undo knows it, opened once.
func (h *Host) recorded(ctx context.Context) *snapshots.Workspace {
	h.changes.open.Do(func() {
		dirs := append([]string{h.opts.Cwd}, h.workDirs()...)
		workspace, err := snapshots.OpenWorkspace(context.WithoutCancel(ctx), h.opts.AgentDir, dirs, h.opts.Env)
		if err != nil {
			h.log.Warn("undo: open the snapshots", "error", err)
			return
		}
		h.changes.workspace = workspace
	})
	return h.changes.workspace
}

// prepareChanges takes the first snapshot of the session, which reads every
// file, beside its first turn. The first change waits for it.
func (h *Host) prepareChanges(ctx context.Context) {
	// A workflow without file tools, such as ops, changes no project.
	if !h.toolKnown(toolloop.EditToolName) {
		return
	}
	h.changes.prepare.Do(func() {
		prepared := make(chan struct{})
		h.changes.prepared.Store(&prepared)
		h.spawn(func() {
			defer close(prepared)
			if workspace := h.recorded(ctx); workspace != nil {
				if _, err := workspace.Begin(ctx); err != nil && ctx.Err() == nil {
					h.log.Warn("undo: record the project", "error", err)
				}
			}
		})
	})
}

// watchChanges records what a tool changes: it is called before the tool runs
// and what it returns after. Only what happens in between counts as the
// model's. No name stands for an agent that uses tools of its own.
func (h *Host) watchChanges(ctx context.Context, tool string, args json.RawMessage) (done func()) {
	return h.recordChanges(ctx, tool, args, nil)
}

// watchModel watches a call of the session's model: what it changed and its
// stage does not let it keep goes back, and note says so.
func (h *Host) watchModel(ctx context.Context, tool string, args json.RawMessage, note *string) (done func()) {
	return h.recordChanges(ctx, tool, args, func(window *snapshots.Window) {
		changed, err := window.Changed(ctx)
		if err != nil || len(changed) == 0 {
			return
		}
		input, err := decodeInput(args)
		if err != nil {
			input = nil
		}
		back, said := h.driver.Changed(ctx, adapter.ToolCallEvent{ToolName: workspaceCanonical(tool), Input: input}, changed)
		if len(back) == 0 {
			return
		}
		if _, err := window.PutBack(ctx, func(path string) bool { return !slices.Contains(back, path) }); err != nil {
			*note += "\n\nWhat your call changed could not be put back: " + err.Error()
			return
		}
		*note += said
	})
}

func (h *Host) recordChanges(ctx context.Context, tool string, args json.RawMessage, check func(*snapshots.Window)) (done func()) {
	file := ""
	switch tool {
	case toolloop.EditFileToolName, toolloop.EditToolName, toolloop.WriteToolName:
		var named struct {
			Path string `json:"path"`
		}
		if err := base.Unmarshal(args, &named); err != nil || strings.TrimSpace(named.Path) == "" {
			return func() {}
		}
		file = named.Path
	case "", glossary.Name, toolloop.BashToolName, toolloop.GoCheckToolName, coding.ToolWorkflowCheck:
	default:
		return func() {}
	}
	notice := time.AfterFunc(snapshotNotice, func() {
		h.Notify(LevelInfo, "Recording the project's files for /"+CmdUndo+"; only the first time takes this long.")
	})
	defer notice.Stop()
	// A change before the first snapshot would count as part of the start.
	if prepared := h.changes.prepared.Load(); prepared != nil {
		select {
		case <-*prepared:
		case <-ctx.Done():
		}
	}
	workspace := h.recorded(ctx)
	if workspace == nil {
		return func() {}
	}
	var window *snapshots.Window
	var err error
	if file != "" {
		window, err = workspace.BeginFile(ctx, file)
	} else {
		window, err = workspace.Begin(ctx)
	}
	if err != nil && ctx.Err() == nil {
		h.log.Warn("undo: record the files before a change", "tool", tool, "error", err)
	}
	return func() {
		if check != nil && window != nil {
			check(window)
		}
		edit := snapshots.Edit{Request: h.SessionID(), At: time.Now()}
		if asked := h.lastRequest.Load(); asked != nil {
			edit.Request, edit.Text = asked.id, base.Clip(asked.text, 200)
		}
		// A call that was cancelled changed files as well.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
		defer cancel()
		if err := window.End(ctx, edit); err != nil {
			h.log.Warn("undo: record a change", "tool", tool, "error", err)
		}
	}
}

// nativeTools says whether the session's agent has tools of its own, which
// change files without asking the harness.
func (h *Host) nativeTools() bool {
	return strings.HasPrefix(h.activeRuntime().runtimeKey(), "acp")
}

// requestChange answers /undo, /redo and /changes beside the queue loop, so
// the question does not hold it up. A second one while it is open is ignored.
func (h *Host) requestChange(name string) {
	h.spawn(func() {
		if !h.changes.asking.TryLock() {
			return
		}
		defer h.changes.asking.Unlock()
		if err := h.answerChange(askUser(h.driverCtx), name); err != nil && h.driverCtx.Err() == nil {
			h.emitError(h.SessionID(), err.Error())
		}
	})
}

func (h *Host) answerChange(ctx context.Context, name string) error {
	workspace := h.recorded(ctx)
	if workspace == nil {
		return fmt.Errorf(notRecordedFmt, name)
	}
	if name == CmdChanges {
		edit, diff, err := workspace.Diff(ctx)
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
	if h.queue.Busy() || h.jobs.pending() != nil {
		h.Notify(LevelWarning, fmt.Sprintf(undoBusyFmt, name))
		return nil
	}
	plan, commits, err := h.askChange(ctx, workspace, name)
	if err != nil || plan == nil {
		return err
	}
	// Between turns, so that no model works on the files meanwhile.
	h.enqueue(conversation.Item{Do: func(ctx context.Context) error {
		if err := workspace.Apply(ctx, *plan, commits); err != nil {
			return fmt.Errorf(undoChangedFmt, name, err)
		}
		h.changed(name, plan, commits)
		return nil
	}})
	return nil
}

// askChange plans the undo or redo and has the user agree to it; nil when
// there is nothing to do or they do not. commits says whether to move those.
func (h *Host) askChange(ctx context.Context, workspace *snapshots.Workspace, name string) (plan *snapshots.Plan, commits bool, err error) {
	planned, words := workspace.Undo, undoWords
	if name == CmdRedo {
		planned, words = workspace.Redo, redoWords
	}
	made, err := planned(ctx)
	if errors.Is(err, snapshots.ErrNothing) {
		h.Notify(LevelInfo, words.nothing)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	files, moves := len(made.Changes) > 0, len(made.Commits) > 0
	if !h.HasUI() {
		return &made, false, nil
	}
	var about []string
	options := []string{words.files, changesNo}
	switch {
	case files && moves:
		options = []string{words.both, words.files, changesNo}
	case moves:
		options = []string{words.commits, changesNo}
	case !files:
		// It stands in the way of what came before it.
		options = []string{changesSkip, changesNo}
		about = append(about, words.empty)
	}
	if files {
		about = append(about, listed(describeChanges(made.Changes)))
	}
	if moves {
		about = append(about, "Commits by the model:\n"+listed(indented(made.Commits)))
	}
	if len(made.Kept) > 0 {
		about = append(about, "Left alone, as they changed since:\n"+listed(indented(made.Kept)))
	}
	if len(made.Uncovered) > 0 {
		about = append(about, "Changed as well, but too large to be recorded, so they stay:\n"+listed(indented(made.Uncovered)))
	}
	for _, note := range made.Notes {
		about = append(about, "Note: "+note+".")
	}
	title := fmt.Sprintf(words.title, requestName(made.Edit), ago(time.Since(made.Edit.At))) + "\n\n" + strings.Join(about, "\n\n")
	answer, ok := h.Select(ctx, title, options)
	if !ok || answer == changesNo || !slices.Contains(options, answer) {
		return nil, false, nil
	}
	return &made, answer == words.both || answer == words.commits, nil
}

// changed tells the user, and at its next turn the model, what was done.
func (h *Host) changed(name string, plan *snapshots.Plan, commits bool) {
	paths := make([]string, len(plan.Changes))
	for i, change := range plan.Changes {
		paths[i] = change.Path
	}
	done, again, what := "Undid", CmdRedo, "put back these files"
	if name == CmdRedo {
		done, again, what = "Brought back", CmdUndo, "changed these files again"
	}
	var did, told []string
	if len(paths) > 0 {
		did = append(did, "the changes to "+count(len(paths), "file"))
		told = append(told, what+": "+strings.Join(shortened(paths), ", "))
	}
	if commits {
		did = append(did, count(len(plan.Commits), "commit"))
		told = append(told, done+" these commits: "+strings.Join(shortened(plan.Commits), "; "))
	}
	if len(did) == 0 {
		h.Notify(LevelInfo, "Skipped. /"+name+" goes one message further now.")
		return
	}
	h.Notify("success", fmt.Sprintf("%s %s. /%s reverses this.", done, strings.Join(did, " and "), again))
	h.addNote(fmt.Sprintf(undoNoteFmt, name, strings.Join(told, ", and ")))
}

func shortened(items []string) []string {
	if len(items) <= shownChanges {
		return items
	}
	return append(slices.Clone(items[:shownChanges]), fmt.Sprintf("and %d more", len(items)-shownChanges))
}

func indented(lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = "  " + line
	}
	return out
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

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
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
