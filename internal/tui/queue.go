package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

type queueRestoredMsg struct {
	queue core.Queue
}

func pendingFromQueue(q core.Queue) []pendingInput {
	items := make([]pendingInput, 0, len(q.Steering)+len(q.FollowUp))
	for _, text := range q.Steering {
		items = append(items, pendingInput{text: text, kind: pendingSteer})
	}
	for _, text := range q.FollowUp {
		items = append(items, pendingInput{text: text, kind: pendingFollow})
	}
	return items
}

func queueFromPending(items []pendingInput) core.Queue {
	queue := core.Queue{Steering: []string{}, FollowUp: []string{}}
	for _, item := range items {
		if item.kind == pendingSteer {
			queue.Steering = append(queue.Steering, item.text)
			continue
		}
		queue.FollowUp = append(queue.FollowUp, item.text)
	}
	return queue
}

func queueTexts(q core.Queue) string {
	texts := make([]string, 0, len(q.Steering)+len(q.FollowUp))
	texts = append(texts, q.Steering...)
	texts = append(texts, q.FollowUp...)
	return strings.Join(texts, "\n\n")
}

func (a *ui) applyQueue(q core.Queue) {
	a.pending = pendingFromQueue(q)
}

func (a *ui) restoreQueue(q core.Queue) {
	a.pending = nil
	text := queueTexts(q)
	if text == "" {
		return
	}
	if existing := a.ed.value(); existing != "" {
		text += "\n\n" + existing
	}
	a.ed.setValue(text)
	a.comp.close()
	a.refreshCompletion()
	a.ed.focus()
}

func (a *ui) clearQueueCmd() tea.Cmd {
	run := a.run
	if run == nil {
		if len(a.pending) == 0 {
			return nil
		}
		q := queueFromPending(a.pending)
		a.pending = nil
		return func() tea.Msg {
			return queueRestoredMsg{queue: q}
		}
	}
	ctx := a.ctx
	return func() tea.Msg {
		q, err := run.ClearQueue(ctx)
		if err != nil {
			return actionErrMsg{op: "restore queue", err: err}
		}
		return queueRestoredMsg{queue: q}
	}
}

func (a *ui) dequeue() tea.Cmd {
	return a.clearQueueCmd()
}
