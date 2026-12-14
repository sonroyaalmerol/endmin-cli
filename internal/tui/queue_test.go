package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func altUpKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModAlt}
}

func altQKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt}
}

func ctrlQKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: 'q', Mod: tea.ModCtrl}
}

func queueEventMsg(kind string, queue core.Queue) tea.Msg {
	return eventMsg{ev: core.Event{Type: kind, Data: queue}}
}

func TestBusyFollowUpKeysWaitForUserMessage(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	m.ed.setValue("later")
	m = step(t, m, ctrlQKey())
	steers, follows, _, _, _ := run.recorded()
	if len(steers) != 0 {
		t.Fatalf("steers = %#v, want none", steers)
	}
	if len(follows) != 1 || follows[0] != "later" {
		t.Fatalf("follows = %#v, want later", follows)
	}
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Contains(committed, "later") {
		t.Fatalf("committed = %q, want no line before delivery", committed)
	}
	m.ed.setValue("also later")
	m = step(t, m, altEnterKey())
	_, follows, _, _, _ = run.recorded()
	if len(follows) != 2 || follows[1] != "also later" {
		t.Fatalf("follows = %#v", follows)
	}
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Contains(committed, "also later") {
		t.Fatalf("committed = %q, want no line before delivery", committed)
	}
	m = step(t, m, eventMsg{ev: core.Event{
		Type: eventUserMessage,
		Data: map[string]any{"text": "later", "kind": "followUp"},
	}})
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Count(committed, "later") != 1 {
		t.Fatalf("committed = %q, want one delivered follow-up", committed)
	}
}

func TestQueueUpdateMirrorsAndRendersGroups(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	queue := core.Queue{Steering: []string{"steer one", "steer two"}, FollowUp: []string{"follow one"}}
	m = step(t, m, queueEventMsg(eventQueueUpdate, queue))
	if len(m.pending) != 3 {
		t.Fatalf("pending = %#v, want 3 items", m.pending)
	}
	view := stripped(m.View().Content)
	for _, want := range []string{"Steering", "steer one", "steer two", "Follow-up", "follow one"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view = %q, want %q", view, want)
		}
	}
	if strings.Index(view, "steer one") > strings.Index(view, "follow one") {
		t.Fatalf("view = %q, want steering before follow-up", view)
	}
	m = step(t, m, queueEventMsg(eventQueueUpdate, core.Queue{Steering: []string{}, FollowUp: []string{}}))
	if len(m.pending) != 0 {
		t.Fatalf("pending = %#v, want empty", m.pending)
	}
	view = stripped(m.View().Content)
	if strings.Contains(view, "steer one") || strings.Contains(view, "follow one") {
		t.Fatalf("view = %q, want the queue cleared", view)
	}
}

func TestDequeueRestoresQueueToEditor(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	queue := core.Queue{Steering: []string{"one", "two"}, FollowUp: []string{"three"}}
	run.setQueue(queue)
	m = step(t, m, queueEventMsg(eventQueueUpdate, queue))
	m.ed.setValue("draft")
	m = step(t, m, altUpKey())
	want := "one\n\ntwo\n\nthree\n\ndraft"
	if got := m.ed.value(); got != want {
		t.Fatalf("editor = %q, want %q", got, want)
	}
	if !m.ed.ta.Focused() {
		t.Fatal("the editor should be focused")
	}
	if run.recordedClearCalls() != 1 {
		t.Fatalf("clear calls = %d, want 1", run.recordedClearCalls())
	}
	if len(m.pending) != 0 {
		t.Fatalf("pending = %#v, want the mirror cleared", m.pending)
	}
}

func TestDequeueAltQAndEmptyQueue(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	run.setQueue(core.Queue{FollowUp: []string{"only"}})
	m = step(t, m, altQKey())
	if got := m.ed.value(); got != "only" {
		t.Fatalf("editor = %q, want only", got)
	}
	m.ed.setValue("draft")
	m = step(t, m, altUpKey())
	if got := m.ed.value(); got != "draft" {
		t.Fatalf("editor = %q, want the draft unchanged", got)
	}
}

func TestDequeueRestoresLocalPendingBeforeRunStarts(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ed.setValue("first")
	_, first := m.Update(enterKey())
	_ = execCmds(first)
	m.ed.setValue("second")
	m = step(t, m, enterKey())
	if len(m.pending) != 1 {
		t.Fatalf("pending = %#v, want the local pre-run prompt", m.pending)
	}
	m = step(t, m, altUpKey())
	if len(m.pending) != 0 {
		t.Fatalf("pending = %#v, want the local prompt restored", m.pending)
	}
	if got := m.ed.value(); got != "second" {
		t.Fatalf("editor = %q, want second", got)
	}
}

func TestQueueRestoredEventRestoresEditor(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m.ed.setValue("draft")
	queue := core.Queue{Steering: []string{"steer"}, FollowUp: []string{"follow"}}
	m = step(t, m, queueEventMsg(eventQueueRestored, queue))
	if got := m.ed.value(); got != "steer\n\nfollow\n\ndraft" {
		t.Fatalf("editor = %q", got)
	}
}

func TestEscapeRestoresQueueThenAborts(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	queue := core.Queue{Steering: []string{"queued work"}}
	run.setQueue(queue)
	m = step(t, m, queueEventMsg(eventQueueUpdate, queue))
	m = step(t, m, escKey())
	ops := run.recordedOps()
	if len(ops) != 2 || ops[0] != "clear" || ops[1] != "abort" {
		t.Fatalf("ops = %#v, want clear then abort", ops)
	}
	_, _, _, _, aborts := run.recorded()
	if aborts != 1 {
		t.Fatalf("aborts = %d, want 1", aborts)
	}
	if got := m.ed.value(); got != "queued work" {
		t.Fatalf("editor = %q, want the restored queue", got)
	}
}
