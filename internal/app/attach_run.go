package app

import (
	"context"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

// liveRunPrefix marks a run going on, among the saved sessions to resume.
const liveRunPrefix = "run:"

// liveRuns are the runs going on that the terminal could attach to, newest
// first: those in cwd, or every one.
func (a *App) liveRuns(cwd string, all bool) []core.State {
	attacher := a.opts.Backend
	var current string
	if a.run != nil {
		current = a.run.State().RunID
	}
	var out []core.State
	for _, state := range attacher.Live() {
		if state.Status == core.StatusClosed || state.RunID == current {
			continue
		}
		if !all && state.Info.Cwd != cwd {
			continue
		}
		out = append(out, state)
	}
	slices.SortFunc(out, func(x, y core.State) int { return y.Info.Started.Compare(x.Info.Started) })
	return out
}

func liveRunLabel(state core.State) string {
	status := "running"
	switch {
	case state.Activity.WaitingForUser:
		status = "waiting for you"
	case !state.Activity.Busy:
		status = "idle"
	}
	title := strings.TrimSpace(firstLine(state.Info.Text))
	if title == "" {
		title = "untitled"
	}
	return strings.Join([]string{"● " + status, truncateLabel(title, 60), relativeTime(state.Info.Started), state.Info.Cwd}, " · ")
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func truncateLabel(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

// storedRunPrefix marks a saved run, among the sessions to resume.
const storedRunPrefix = "saved:"

// storedRuns are the saved runs not going on, of cwd or every folder.
func (a *App) storedRuns(cwd string, all bool) []core.StoredRun {
	attacher := a.opts.Backend
	return attacher.Stored(cwd, all)
}

func storedRunLabel(run core.StoredRun) string {
	title := strings.TrimSpace(run.Title)
	if title == "" {
		title = strings.TrimSpace(firstLine(run.Info.Text))
	}
	if title == "" {
		title = "untitled"
	}
	return strings.Join([]string{truncateLabel(title, 60), relativeTime(run.Updated), run.Info.Cwd}, " · ")
}

func (a *App) restoreRunID(runID string) Cmd {
	for _, run := range a.storedRuns(a.opts.Cwd, true) {
		if run.ID == runID {
			return a.restoreRun(run)
		}
	}
	return a.restoreRun(core.StoredRun{ID: runID})
}

// restoreRun starts a saved run again in the daemon and follows it, from
// its start.
func (a *App) restoreRun(run core.StoredRun) Cmd {
	attacher := a.opts.Backend
	return a.followRun(run.Info, run.Title, func(ctx context.Context) (Runner, error) {
		return attacher.Restore(ctx, run.ID)
	})
}

// attachRun shows the run that goes on in the daemon, as it went from its
// start, and follows it from there. The run the terminal showed before goes
// on without it.
func (a *App) attachRun(runID string) Cmd {
	attacher := a.opts.Backend
	var info core.RunInfo
	for _, state := range attacher.Live() {
		if state.RunID == runID {
			info = state.Info
		}
	}
	return a.followRun(info, "", func(ctx context.Context) (Runner, error) {
		return attacher.Attach(ctx, runID)
	})
}

// followRun leaves the run the terminal shows, shows the one open gets, as it
// went from its start, and follows it from there.
func (a *App) followRun(info core.RunInfo, title string, open func(context.Context) (Runner, error)) Cmd {
	a.resetSession()
	a.tr.Clear()
	a.enter(info.Cwd, info.AddDirs)
	a.sessionName = title
	if text := strings.TrimSpace(info.Text); text != "" {
		a.tr.PushUser(text)
	}
	a.startPend = true
	ctx, gen := a.ctx, a.gen
	attach := func() Msg {
		run, err := open(ctx)
		if err != nil {
			return runErrMsg{err: err, gen: gen}
		}
		return started(run, gen)
	}
	return attach
}
