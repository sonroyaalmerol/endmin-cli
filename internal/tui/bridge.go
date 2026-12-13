package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

const renderTickDelay = 33 * time.Millisecond

type eventMsg struct {
	ev core.Event
}

type eventsMsg struct {
	evs []core.Event
}

const maxEventBatch = 256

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

func tickCmd() tea.Cmd {
	return tea.Tick(renderTickDelay, func(time.Time) tea.Msg {
		return renderTickMsg{}
	})
}

type actionErrMsg struct {
	op  string
	err error
}

type exitArmExpiredMsg struct{}

func listen(sub *core.Subscription, done <-chan struct{}) tea.Cmd {
	return func() tea.Msg {
		events := make([]core.Event, 0, 8)
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				return runClosedMsg{sub: sub}
			}
			events = append(events, ev)
		case <-done:
			return runClosedMsg{sub: sub}
		}
		for len(events) < maxEventBatch {
			select {
			case ev, ok := <-sub.Events():
				if !ok {
					return eventsMsg{evs: events}
				}
				events = append(events, ev)
			default:
				return eventsMsg{evs: events}
			}
		}
		return eventsMsg{evs: events}
	}
}
