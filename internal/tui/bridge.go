package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

type eventMsg struct {
	ev core.Event
}

type runClosedMsg struct {
	sub *core.Subscription
}

type runStartedMsg struct {
	run Runner
	sub *core.Subscription
	gen int
}

type runErrMsg struct {
	err error
	gen int
}

type modelsMsg struct {
	gen  int
	rows []modelRow
	err  error
}

type filesMsg struct {
	files []string
	err   error
}

type renderTickMsg struct{}

type actionErrMsg struct {
	op  string
	err error
}

type exitArmExpiredMsg struct{}

func listen(sub *core.Subscription, done <-chan struct{}) tea.Cmd {
	return func() tea.Msg {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				return runClosedMsg{sub: sub}
			}
			return eventMsg{ev: ev}
		case <-done:
			return runClosedMsg{sub: sub}
		}
	}
}
