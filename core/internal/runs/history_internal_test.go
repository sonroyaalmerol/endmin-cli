package runs

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

func TestRecordJoinsStreamedTextOfOneSession(t *testing.T) {
	chunk := func(kind agent.EventType, session, text string) Event {
		return Event{Type: string(kind), SessionID: session, Data: agent.TextChunk{Content: acp.TextBlock(text)}}
	}
	var h History
	for _, event := range []Event{
		chunk(agent.EventMessageChunk, "a", "Hel"),
		chunk(agent.EventMessageChunk, "a", "lo"),
		chunk(agent.EventThoughtChunk, "a", "hmm"),
		chunk(agent.EventMessageChunk, "b", "other"),
		{Type: string(agent.EventTurnEnd), SessionID: "b"},
		chunk(agent.EventMessageChunk, "b", "after"),
	} {
		h.record(event)
	}
	history, sub := h.Attach(pubsub.New[Event](0))
	sub.Unsubscribe()
	want := []string{"Hello", "hmm", "other", "", "after"}
	if len(history) != len(want) {
		t.Fatalf("history = %d events, want %d: %+v", len(history), len(want), history)
	}
	for i, text := range want {
		got := ""
		if data, ok := history[i].Data.(agent.TextChunk); ok {
			got = data.Content.Text
		}
		if got != text {
			t.Fatalf("event %d text = %q, want %q", i, got, text)
		}
	}
}

func TestWorkerStepsLeaveTheWindowBeforeWhatWasSaid(t *testing.T) {
	var w eventWindow
	w.push(Event{Type: string(EventUserMessage), Seq: 1})
	w.push(Event{Type: "session_status", Seq: 2})
	for i := range 5 * historyMaxEvents {
		w.push(Event{Type: "worker_activity", Seq: uint64(i + 3), Data: worker.Activity{Label: "Implementer"}})
		if i%500 == 0 {
			w.push(Event{Type: "session_status", Seq: uint64(i + 3)})
		}
	}
	w.push(Event{Type: "worker_activity", Data: worker.Activity{Label: "Implementer", Done: true}})
	if w.events[0].Type != string(EventUserMessage) {
		t.Fatalf("oldest kept = %+v, want the user's message", w.events[0])
	}
	statuses := 0
	for _, event := range w.events {
		if event.Type == "session_status" {
			statuses++
		}
	}
	if statuses > 3 {
		t.Fatalf("%d of 11 status snapshots kept, want the replaced ones dropped", statuses)
	}
	if len(w.events) > historyMaxEvents {
		t.Fatalf("window holds %d events, more than %d", len(w.events), historyMaxEvents)
	}
}
