package tui

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestListenDeliversEvents(t *testing.T) {
	run := newFakeRun()
	want := core.Event{Type: eventMessageChunk}
	run.send(want)
	msg := listen(run.Subscribe(), nil)()
	got, ok := msg.(eventsMsg)
	if !ok {
		t.Fatalf("listen returned %T", msg)
	}
	if len(got.evs) != 1 || got.evs[0].Type != eventMessageChunk {
		t.Fatalf("listen returned %#v", got.evs)
	}
}

func TestListenBatchesQueuedEvents(t *testing.T) {
	run := newFakeRun()
	run.send(core.Event{Type: eventMessageChunk})
	run.send(core.Event{Type: eventThoughtChunk})
	run.send(core.Event{Type: eventTurnEnd})
	msg := listen(run.Subscribe(), nil)()
	got, ok := msg.(eventsMsg)
	if !ok {
		t.Fatalf("listen returned %T", msg)
	}
	if len(got.evs) != 3 {
		t.Fatalf("events = %d, want 3", len(got.evs))
	}
	if got.evs[0].Type != eventMessageChunk || got.evs[1].Type != eventThoughtChunk || got.evs[2].Type != eventTurnEnd {
		t.Fatalf("events = %#v", got.evs)
	}
}

func TestListenDeliversBatchBeforeClose(t *testing.T) {
	run := newFakeRun()
	run.send(core.Event{Type: eventMessageChunk})
	run.sendClosed()
	msg := listen(run.Subscribe(), nil)()
	got, ok := msg.(eventsMsg)
	if !ok {
		t.Fatalf("listen returned %T, want the drained batch", msg)
	}
	if len(got.evs) != 1 {
		t.Fatalf("events = %d, want 1", len(got.evs))
	}
	msg = listen(run.Subscribe(), nil)()
	if _, ok := msg.(runClosedMsg); !ok {
		t.Fatalf("second listen returned %T, want runClosedMsg", msg)
	}
}

func TestListenReportsClosedRun(t *testing.T) {
	run := newFakeRun()
	run.sendClosed()
	msg := listen(run.Subscribe(), nil)()
	if _, ok := msg.(runClosedMsg); !ok {
		t.Fatalf("listen returned %T", msg)
	}
}

func TestFakeBackendRecordsStart(t *testing.T) {
	run := newFakeRun()
	backend := &fakeBackend{run: run}
	got, err := backend.StartRun(t.Context(), core.Task{Text: "hello", Model: "test/model"})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	if got != run {
		t.Fatalf("StartRun returned %T", got)
	}
	starts := backend.starts()
	if len(starts) != 1 || starts[0].Text != "hello" || starts[0].Model != "test/model" {
		t.Fatalf("starts = %#v", starts)
	}
}
