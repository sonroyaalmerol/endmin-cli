package core

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
)

func TestRecordJoinsStreamedTextOfOneSession(t *testing.T) {
	chunk := func(kind agent.EventType, session, text string) Event {
		return Event{Type: string(kind), SessionID: session, Data: agent.TextChunk{Content: acp.TextBlock(text)}}
	}
	var r Run
	for _, event := range []Event{
		chunk(agent.EventMessageChunk, "a", "Hel"),
		chunk(agent.EventMessageChunk, "a", "lo"),
		chunk(agent.EventThoughtChunk, "a", "hmm"),
		chunk(agent.EventMessageChunk, "b", "other"),
		{Type: string(agent.EventTurnEnd), SessionID: "b"},
		chunk(agent.EventMessageChunk, "b", "after"),
	} {
		r.record(event)
	}
	r.bus = pubsub.New[Event](0)
	history, sub := r.Attach()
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
