package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

// liveRunPrefix marks a run going on, among the saved sessions to resume.
const liveRunPrefix = "run:"

// liveRuns are the runs going on that the terminal could attach to, newest
// first: those in cwd, or every one.
func (a *ui) liveRuns(cwd string, all bool) []core.State {
	attacher, ok := a.opts.Backend.(Attacher)
	if !ok {
		return nil
	}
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

// attachRun shows the run that goes on in the daemon, as it went from its
// start, and follows it from there. The run the terminal showed before goes
// on without it.
func (a *ui) attachRun(runID string) tea.Cmd {
	attacher, ok := a.opts.Backend.(Attacher)
	if !ok {
		a.notice("error", "these runs end with the terminal; there is nothing to attach to")
		return a.commitCmd()
	}
	var info core.RunInfo
	for _, state := range attacher.Live() {
		if state.RunID == runID {
			info = state.Info
		}
	}
	leave := a.leaveRunCmd()
	a.settleTranscript()
	a.closeJournal(true)
	a.resetSession()
	a.startupPin = false
	a.tr.Clear()
	a.applySessionHeader(settings.SessionHeader{Cwd: info.Cwd, AddDirs: info.AddDirs})
	a.tr.SetHeader(a.header())
	a.follow = true
	if text := strings.TrimSpace(info.Text); text != "" {
		a.tr.PushUser(text)
	}
	a.startPend = true
	ctx, gen := a.ctx, a.gen
	attach := func() tea.Msg {
		run, err := attacher.Attach(ctx, runID)
		if err != nil {
			return runErrMsg{err: err, gen: gen}
		}
		return runStartedMsg{run: run, sub: run.Subscribe(), gen: gen}
	}
	return tea.Batch(leave, attach, a.commitCmd(), a.ensureAnim())
}
