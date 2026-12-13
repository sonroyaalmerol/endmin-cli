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
	got, ok := msg.(eventMsg)
	if !ok {
		t.Fatalf("listen returned %T", msg)
	}
	if got.ev.Type != eventMessageChunk {
		t.Fatalf("listen returned %#v", got.ev)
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
