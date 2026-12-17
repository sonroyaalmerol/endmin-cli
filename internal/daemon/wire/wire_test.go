package wire

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func chunk(seq uint64, session, text string) core.Event {
	return WithText(core.Event{Type: string(agent.EventMessageChunk), SessionID: session, Seq: seq}, text)
}

func texts(t *testing.T, events []core.Event) []string {
	t.Helper()
	out := make([]string, len(events))
	for i, event := range events {
		out[i], _ = ChunkText(event)
	}
	return out
}

func TestMissedLeavesOutTheTextAFrontendHas(t *testing.T) {
	// The run streamed "Hello" in three chunks, seq 2 to 4, then ended the
	// turn; the frontend got up to seq 3, "Hel".
	history := []core.Event{
		{Type: "turn_start", Seq: 1},
		chunk(4, "a", "Hello"),
		{Type: "turn_end", Seq: 5},
	}
	var have Stretch
	for _, event := range []core.Event{chunk(2, "a", "He"), chunk(3, "a", "l")} {
		have.Add(event)
	}
	got := Missed(history, 3, have)
	if len(got) != 2 || got[1].Type != "turn_end" {
		t.Fatalf("missed = %+v", got)
	}
	if text := texts(t, got)[0]; text != "lo" {
		t.Fatalf("missed text = %q, want %q", text, "lo")
	}
	if got := Missed(history, 0, Stretch{}); len(got) != 3 {
		t.Fatalf("missed from the start = %d events, want 3", len(got))
	}
	if got := Missed(history, 5, Stretch{}); len(got) != 0 {
		t.Fatalf("missed when up to date = %+v", got)
	}
}

func TestJoinMergesFollowingChunksOfOneStretch(t *testing.T) {
	got := Join([]core.Event{
		chunk(1, "a", "a"), chunk(2, "a", "b"), chunk(3, "b", "c"),
		{Type: "turn_end", Seq: 4}, chunk(5, "b", "d"),
	})
	want := []string{"ab", "c", "", "d"}
	if len(got) != len(want) {
		t.Fatalf("joined = %+v", got)
	}
	for i, text := range texts(t, got) {
		if text != want[i] {
			t.Fatalf("joined %d = %q, want %q", i, text, want[i])
		}
	}
	if got[0].Seq != 2 {
		t.Fatalf("joined seq = %d, want the last chunk's, 2", got[0].Seq)
	}
}
