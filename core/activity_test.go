package core

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

func TestActivityIsWhatTheQueueHolds(t *testing.T) {
	h := &Host{queue: newTestQueue(), ui: &uiWaiters{wait: map[string]chan uiAnswer{}}, sess: &sessionState{}, driver: &routing.Driver{}}
	if h.Activity().Busy {
		t.Fatal("busy without work")
	}
	h.queue.Push(conversation.Item{Start: true, Text: "task"})
	if !h.Activity().Busy {
		t.Fatal("idle with work queued")
	}
	h.queue.Next()
	if !h.Activity().Busy {
		t.Fatal("idle with work in hand")
	}
	h.queue.Abort() // gives the item back; the driver is still on it
	if !h.Activity().Busy {
		t.Fatal("idle before the driver let go")
	}
	id := h.ui.add(make(chan uiAnswer, 1))
	if activity := h.Activity(); !activity.WaitingForUser || activity.Quiet(time.Now().Add(time.Hour)) != 0 {
		t.Fatalf("with a question open: %+v", activity)
	}
	h.ui.forget(id)
	h.queue.Release()
	if h.Activity().Busy {
		t.Fatal("busy after the work was done")
	}
}

func TestActivityNamesTheStepAWorkerIsOn(t *testing.T) {
	h := &Host{queue: newTestQueue(), ui: &uiWaiters{wait: map[string]chan uiAnswer{}}, sess: &sessionState{}, driver: &routing.Driver{}}
	step := func(id string, event toolloop.LoopEvent, done bool) {
		h.vitals.Worker(worker.Activity{Worker: id, Label: "Scout " + id, Done: done, LoopEvent: event})
	}
	step("a", toolloop.LoopEvent{Kind: worker.Started}, false)
	if h.Activity().Busy {
		t.Fatal("a worker without a tool call that runs it makes the session busy")
	}
	job := toolbridge.NewJob("j", "discover_worker", nil)
	h.jobs.Add(job)
	expect := func(want string) {
		t.Helper()
		if activity := h.Activity(); !activity.Busy || activity.Doing != want || activity.LastSign.IsZero() {
			t.Fatalf("activity = %+v, want %q", activity, want)
		}
	}
	expect("Scout a: waiting for the model")
	step("a", toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: "scout_read"}, false)
	expect("Scout a: scout_read")
	step("b", toolloop.LoopEvent{Kind: worker.Started}, false)
	step("b", toolloop.LoopEvent{}, true)
	expect("Scout a: scout_read")
	step("a", toolloop.LoopEvent{}, true)
	expect("discover_worker")
	h.jobs.Remove("j")
	if h.Activity().Busy {
		t.Fatal("busy after the tool call ended")
	}
}
