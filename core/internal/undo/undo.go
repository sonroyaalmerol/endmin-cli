package undo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const (
	CmdUndo    = "undo"
	CmdRedo    = "redo"
	CmdChanges = "changes"
)

type Host interface {
	Cwd() string
	AgentDir() string
	Env() []string
	WorkDirs() []string
	Log() *slog.Logger
	Spawn(func()) bool
	ToolKnown(name string) bool
	DriverChanged(ctx context.Context, tool string, args json.RawMessage, changed []string) ([]string, string)
	Notify(level, message string)
	SessionID() string
	LastRequest() (id, text string, ok bool)
	HasUI() bool
	Select(ctx context.Context, title string, options []string) (string, bool)
	Busy() bool
	Editor(ctx context.Context, title, content string)
	Enqueue(func(context.Context) error)
	AddNote(text string)
	EmitError(sessionID, message string)
	UserContext() context.Context
}

type changeWords struct {
	title, files, commits, both, empty, nothing string
}

const NothingToUndo = "There are no changes to undo in this project."

var (
	undoWords = changeWords{
		title:   "Undo what was changed for “%s” (%s)?",
		files:   "Undo the changes to the files",
		commits: "Take back the commits, and keep the files as they are",
		both:    "Undo the changes to the files and the commits",
		empty:   "None of it can be put back safely.",
		nothing: NothingToUndo,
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
	NotRecordedFmt = "/%s: the project's files could not be recorded; the log says why"
	BusyFmt        = "/%s waits until the files are at rest: stop the turn first, or let it finish."
	undoChangedFmt = "a file changed while the question was open, so nothing was done; run /%s again (%w)"
	undoNoteFmt    = "[The user ran /%s, which %s. Read the files again before you rely on what you know of them, and do not repeat undone work unless asked.]\n\n"

	shownChanges   = 12
	requestClip    = 60
	finishTimeout  = time.Minute
	snapshotNotice = 3 * time.Second
)

type ChangeLog struct {
	host      Host
	open      sync.Once
	workspace *snapshots.Workspace
	prepare   sync.Once
	prepared  atomic.Pointer[chan struct{}]
	asking    asking
}

func NewChangeLog(host Host) *ChangeLog {
	c := &ChangeLog{host: host}
	c.asking.changed.L = &c.asking.mu
	return c
}

func (c *ChangeLog) Recorded(ctx context.Context) *snapshots.Workspace {
	c.open.Do(func() {
		dirs := append([]string{c.host.Cwd()}, c.host.WorkDirs()...)
		workspace, err := snapshots.OpenWorkspace(context.WithoutCancel(ctx), c.host.AgentDir(), dirs, c.host.Env())
		if err != nil {
			c.host.Log().Warn("undo: open the snapshots", "error", err)
			return
		}
		c.workspace = workspace
	})
	return c.workspace
}

func (c *ChangeLog) Prepare(ctx context.Context) {
	if !c.host.ToolKnown(toolloop.EditToolName) {
		return
	}
	c.prepare.Do(func() {
		prepared := make(chan struct{})
		c.prepared.Store(&prepared)
		c.host.Spawn(func() {
			defer close(prepared)
			if workspace := c.Recorded(ctx); workspace != nil {
				if _, err := workspace.Begin(ctx); err != nil && ctx.Err() == nil {
					c.host.Log().Warn("undo: record the project", "error", err)
				}
			}
		})
	})
}

func (c *ChangeLog) Watch(ctx context.Context, tool string, args json.RawMessage) func() {
	return c.recordChanges(ctx, tool, args, nil)
}

func (c *ChangeLog) WatchModel(ctx context.Context, tool string, args json.RawMessage, note *string) func() {
	return c.recordChanges(ctx, tool, args, func(window *snapshots.Window) {
		changed, err := window.Changed(ctx)
		if err != nil || len(changed) == 0 {
			return
		}
		back, said := c.host.DriverChanged(ctx, tool, args, changed)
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

func (c *ChangeLog) recordChanges(ctx context.Context, tool string, args json.RawMessage, check func(*snapshots.Window)) (done func()) {
	var files []string
	switch tool {
	case toolloop.EditFileToolName, toolloop.EditToolName, toolloop.WriteToolName:
		var named struct {
			Path string `json:"path"`
		}
		if err := base.Unmarshal(args, &named); err != nil {
			return func() {}
		}
		files = slices.DeleteFunc(append(toolloop.EditPaths(args), named.Path), func(path string) bool { return strings.TrimSpace(path) == "" })
		if len(files) == 0 {
			return func() {}
		}
	case toolloop.RunScriptToolName:
		var parsed struct {
			Write bool `json:"write"`
		}
		if err := base.Unmarshal(args, &parsed); err != nil || !parsed.Write {
			return func() {}
		}
	case "", glossary.Name, toolloop.RunProgramToolName, toolloop.BackgroundToolName, toolloop.ProjectCheckToolName, coding.ToolWorkflowCheck:
	default:
		return func() {}
	}
	notice := time.AfterFunc(snapshotNotice, func() {
		c.host.Notify(spec.LevelInfo, "Recording the project's files for /"+CmdUndo+"; only the first time takes this long.")
	})
	defer notice.Stop()
	if prepared := c.prepared.Load(); prepared != nil {
		select {
		case <-*prepared:
		case <-ctx.Done():
		}
	}
	workspace := c.Recorded(ctx)
	if workspace == nil {
		return func() {}
	}
	var window *snapshots.Window
	var err error
	if len(files) > 0 {
		window, err = workspace.BeginFiles(ctx, files...)
	} else {
		window, err = workspace.Begin(ctx)
	}
	if err != nil && ctx.Err() == nil {
		c.host.Log().Warn("undo: record the files before a change", "tool", tool, "error", err)
	}
	return func() {
		if check != nil && window != nil {
			check(window)
		}
		edit := snapshots.Edit{Request: c.host.SessionID(), At: time.Now()}
		if id, text, ok := c.host.LastRequest(); ok {
			edit.Request, edit.Text = id, base.Clip(text, 200)
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
		defer cancel()
		if err := window.End(ctx, edit); err != nil {
			c.host.Log().Warn("undo: record a change", "tool", tool, "error", err)
		}
	}
}

func (c *ChangeLog) RequestChange(name string) {
	c.host.Spawn(func() {
		if !c.BeginAsk() {
			return
		}
		defer c.EndAsk()
		ctx := c.host.UserContext()
		if err := c.answerChange(ctx, name); err != nil && ctx.Err() == nil {
			c.host.EmitError(c.host.SessionID(), err.Error())
		}
	})
}

func (c *ChangeLog) BeginAsk() bool { return c.asking.begin() }
func (c *ChangeLog) EndAsk()        { c.asking.set(askIdle) }
func (c *ChangeLog) Idle() bool     { return c.asking.idle() }

// AskOpen runs show, which has a question open until it returns.
func (c *ChangeLog) AskOpen(show func()) {
	c.asking.set(askOpen)
	defer c.asking.set(askWorking)
	show()
}

func (c *ChangeLog) answerChange(ctx context.Context, name string) error {
	workspace := c.Recorded(ctx)
	if workspace == nil {
		return fmt.Errorf(NotRecordedFmt, name)
	}
	if name == CmdChanges {
		edit, diff, err := workspace.Diff(ctx)
		if errors.Is(err, snapshots.ErrNothing) {
			c.host.Notify(spec.LevelInfo, nothingChanges)
			return nil
		}
		if err != nil {
			return err
		}
		c.AskOpen(func() { c.host.Editor(ctx, "Changes for "+requestName(edit), diff) })
		return nil
	}
	if c.host.Busy() {
		c.host.Notify(spec.LevelWarning, fmt.Sprintf(BusyFmt, name))
		return nil
	}
	plan, commits, err := c.askChange(ctx, workspace, name)
	if err != nil || plan == nil {
		return err
	}
	c.host.Enqueue(func(ctx context.Context) error {
		if err := workspace.Apply(ctx, *plan, commits); err != nil {
			return fmt.Errorf(undoChangedFmt, name, err)
		}
		c.changed(name, plan, commits)
		return nil
	})
	return nil
}

func (c *ChangeLog) askChange(ctx context.Context, workspace *snapshots.Workspace, name string) (plan *snapshots.Plan, commits bool, err error) {
	planned, words := workspace.Undo, undoWords
	if name == CmdRedo {
		planned, words = workspace.Redo, redoWords
	}
	made, err := planned(ctx)
	if errors.Is(err, snapshots.ErrNothing) {
		c.host.Notify(spec.LevelInfo, words.nothing)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	files, moves := len(made.Changes) > 0, len(made.Commits) > 0
	if !c.host.HasUI() {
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
		options = []string{changesSkip, changesNo}
		about = append(about, words.empty)
	}
	if files {
		about = append(about, Listed(describeChanges(made.Changes)))
	}
	if moves {
		about = append(about, "Commits by the model:\n"+Listed(indented(made.Commits)))
	}
	if len(made.Kept) > 0 {
		about = append(about, "Left alone, as they changed since:\n"+Listed(indented(made.Kept)))
	}
	if len(made.Uncovered) > 0 {
		about = append(about, "Changed as well, but not recorded as they are large or compiled, so they stay:\n"+Listed(indented(made.Uncovered)))
	}
	for _, note := range made.Notes {
		about = append(about, "Note: "+note+".")
	}
	title := fmt.Sprintf(words.title, requestName(made.Edit), Ago(time.Since(made.Edit.At))) + "\n\n" + strings.Join(about, "\n\n")
	var answer string
	var ok bool
	c.AskOpen(func() { answer, ok = c.host.Select(ctx, title, options) })
	if !ok || answer == changesNo || !slices.Contains(options, answer) {
		return nil, false, nil
	}
	return &made, answer == words.both || answer == words.commits, nil
}

func (c *ChangeLog) changed(name string, plan *snapshots.Plan, commits bool) {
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
		did = append(did, "the changes to "+Count(len(paths), "file"))
		told = append(told, what+": "+strings.Join(shortened(paths), ", "))
	}
	if commits {
		did = append(did, Count(len(plan.Commits), "commit"))
		told = append(told, done+" these commits: "+strings.Join(shortened(plan.Commits), "; "))
	}
	if len(did) == 0 {
		c.host.Notify(spec.LevelInfo, "Skipped. /"+name+" goes one message further now.")
		return
	}
	c.host.Notify("success", fmt.Sprintf("%s %s. /%s reverses this.", done, strings.Join(did, " and "), again))
	c.host.AddNote(fmt.Sprintf(undoNoteFmt, name, strings.Join(told, ", and ")))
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

func Listed(lines []string) string {
	if len(lines) <= shownChanges {
		return strings.Join(lines, "\n")
	}
	return fmt.Sprintf("%s\n  … and %d more", strings.Join(lines[:shownChanges], "\n"), len(lines)-shownChanges)
}

func Count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func Ago(d time.Duration) string {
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
