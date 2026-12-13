package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
)

const animTickDelay = 33 * time.Millisecond

type animTickMsg struct {
	gen int
}

func animTickCmd(gen int) tea.Cmd {
	return tea.Tick(animTickDelay, func(time.Time) tea.Msg {
		return animTickMsg{gen: gen}
	})
}

func (a *app) ensureAnim() tea.Cmd {
	if a.animArmed || !a.needsAnim() {
		return nil
	}
	a.animArmed = true
	a.animGen++
	return animTickCmd(a.animGen)
}

func (a *app) needsAnim() bool {
	return a.working() || a.tr.Backlog()
}
