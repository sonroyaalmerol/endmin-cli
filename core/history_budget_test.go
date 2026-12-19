package core

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
)

func TestHistoryTrimsToEventCountBudget(t *testing.T) {
	var r Run
	total := historyMaxEvents + 25
	for i := 1; i <= total; i++ {
		r.record(Event{Type: "note", Seq: uint64(i)})
	}
	if len(r.history) != historyMaxEvents {
		t.Fatalf("history len = %d, want %d events", len(r.history), historyMaxEvents)
	}
	if r.history[0].Seq != uint64(total-historyMaxEvents+1) {
		t.Fatalf("oldest kept seq = %d, want %d", r.history[0].Seq, total-historyMaxEvents+1)
	}
	if r.history[len(r.history)-1].Seq != uint64(total) {
		t.Fatalf("newest kept seq = %d, want %d", r.history[len(r.history)-1].Seq, total)
	}
}

func TestHistoryTrimsToByteBudget(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), historyMaxBytes/4)
	var r Run
	for i := 1; i <= 4; i++ {
		r.record(Event{Type: "note", Seq: uint64(i), Data: cbor.Raw(append([]byte(nil), payload...))})
	}
	if len(r.history) != 3 {
		t.Fatalf("history len = %d, want 3 events within the byte budget", len(r.history))
	}
	if r.history[0].Seq != 2 || r.history[2].Seq != 4 {
		t.Fatalf("kept seqs = %d..%d, want 2..4", r.history[0].Seq, r.history[2].Seq)
	}
	if r.historyBytes > historyMaxBytes {
		t.Fatalf("historyBytes = %d, want at most %d", r.historyBytes, historyMaxBytes)
	}
}

func TestHistoryKeepsAnEventThatAloneExceedsTheByteBudget(t *testing.T) {
	var r Run
	huge := cbor.Raw(bytes.Repeat([]byte("a"), historyMaxBytes+1))
	r.record(Event{Type: "note", Seq: 1, Data: huge})
	if len(r.history) != 1 || r.history[0].Seq != 1 {
		t.Fatalf("history = %+v, want the single oversized event kept", r.history)
	}
}

func TestHistoryChargesUserImagesToTheByteBudget(t *testing.T) {
	var r Run
	r.record(Event{Type: "note", Seq: 1})
	r.record(Event{Type: string(EventUserImages), Seq: 2, Data: UserImagesData{Images: []ImageData{{MediaType: "image/png", Data: strings.Repeat("a", historyMaxBytes)}}}})
	if len(r.history) != 1 {
		t.Fatalf("history length = %d, want 1 because the user images exceed the byte budget", len(r.history))
	}
	if r.history[0].Seq != 2 {
		t.Fatalf("history first seq = %d, want 2", r.history[0].Seq)
	}
}

func TestHistoryStretchAccountingStaysExact(t *testing.T) {
	var r Run
	chunk := func(seq uint64, text string) Event {
		return Event{
			Type: string(agent.EventMessageChunk),
			Data: agent.TextChunk{Content: acp.TextBlock(text)},
			Seq:  seq,
		}
	}
	r.record(chunk(1, "Hel"))
	started := eventBytes(r.history[0])
	if r.historyBytes != started {
		t.Fatalf("historyBytes after first chunk = %d, want %d", r.historyBytes, started)
	}
	r.record(chunk(2, "lo"))
	if len(r.history) != 1 {
		t.Fatalf("history len = %d, want 1 joined stretch", len(r.history))
	}
	if want := started + len("lo"); r.historyBytes != want {
		t.Fatalf("historyBytes while stretching = %d, want %d", r.historyBytes, want)
	}
	r.record(Event{Type: "note", Seq: 3})
	completed := eventBytes(r.history[0]) + eventBytes(r.history[1])
	if r.historyBytes != completed {
		t.Fatalf("historyBytes after closing stretch = %d, want %d", r.historyBytes, completed)
	}
}

func TestHistoryReleasesTrimmedEventsFromBackingArray(t *testing.T) {
	r := Run{history: make([]Event, 0, historyMaxEvents+8)}
	for i := 1; i <= historyMaxEvents; i++ {
		r.record(Event{Type: "old", Seq: uint64(i), Data: uiWidget{Lines: []string{"stale"}}})
	}
	backing := r.history[:cap(r.history)]
	r.record(Event{Type: "new", Seq: historyMaxEvents + 1})
	if len(r.history) != historyMaxEvents {
		t.Fatalf("history len = %d, want %d", len(r.history), historyMaxEvents)
	}
	if r.history[0].Seq != 2 || r.history[len(r.history)-1].Seq != historyMaxEvents+1 {
		t.Fatalf("kept seqs = %d..%d, want 2..%d", r.history[0].Seq, r.history[len(r.history)-1].Seq, historyMaxEvents+1)
	}
	for i := len(r.history); i < len(backing); i++ {
		if backing[i].Type != "" || backing[i].Data != nil {
			t.Fatalf("backing slot %d still holds %+v", i, backing[i])
		}
	}
}

func TestHistoryReleasesWholePrefixWhenMostEventsAreDropped(t *testing.T) {
	r := Run{history: make([]Event, 0, 8)}
	for i := 1; i <= 4; i++ {
		r.record(Event{Type: "old", Seq: uint64(i), Data: uiWidget{Lines: []string{"stale"}}})
	}
	backing := r.history[:cap(r.history)]
	huge := cbor.Raw(bytes.Repeat([]byte("a"), historyMaxBytes+1))
	r.record(Event{Type: "new", Seq: 5, Data: huge})
	if len(r.history) != 1 || r.history[0].Seq != 5 {
		t.Fatalf("history = %+v, want only the oversized newest event", r.history)
	}
	for i := 0; i < 4; i++ {
		if backing[i].Type != "" || backing[i].Data != nil {
			t.Fatalf("dropped backing slot %d still holds %+v", i, backing[i])
		}
	}
}

func TestRestoredHistoryKeepsTheSameTailAsLiveHistory(t *testing.T) {
	dir := t.TempDir()
	total := historyMaxEvents + 20
	var file bytes.Buffer
	var live Run
	for i := 1; i <= total; i++ {
		event := Event{RunID: "r", Type: "note", Time: time.Unix(int64(i), 0).UTC(), Seq: uint64(i)}
		live.record(event)
		data, err := cbor.Marshal(storedEvent{RunID: event.RunID, Type: event.Type, Time: event.Time, Seq: event.Seq})
		if err != nil {
			t.Fatal(err)
		}
		file.Write(data)
	}
	if err := os.WriteFile(filepath.Join(dir, eventsFile), file.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := readEvents(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(live.history) != historyMaxEvents {
		t.Fatalf("live history len = %d, want %d before comparing tails", len(live.history), historyMaxEvents)
	}
	if len(restored.events) != len(live.history) {
		t.Fatalf("restored history len = %d, want %d", len(restored.events), len(live.history))
	}
	for i := range live.history {
		if restored.events[i].Seq != live.history[i].Seq {
			t.Fatalf("restored event %d seq = %d, want %d", i, restored.events[i].Seq, live.history[i].Seq)
		}
	}
}

func TestLiveActivitySurvivesHistoryTrimming(t *testing.T) {
	worked := time.Date(2026, 12, 17, 20, 12, 0, 0, time.UTC)
	var live Run
	live.info = RunInfo{Started: worked.Add(-time.Hour)}
	live.record(Event{Type: string(EventUserMessage), Time: worked.Add(-time.Minute), Seq: 1})
	live.record(Event{Type: string(agent.EventTurnEnd), Time: worked, Seq: 2})
	for i := 3; i <= historyMaxEvents+50; i++ {
		live.record(Event{Type: "note", Seq: uint64(i)})
	}
	if len(live.history) != historyMaxEvents {
		t.Fatalf("live history len = %d, want %d", len(live.history), historyMaxEvents)
	}
	if got := live.LastActive(); !got.Equal(worked) {
		t.Fatalf("live LastActive = %v, want %v after trimming", got, worked)
	}
}

func TestRestoredActivityAndSeqSurviveDiskTrimming(t *testing.T) {
	worked := time.Date(2026, 12, 17, 20, 12, 0, 0, time.UTC)
	dir := t.TempDir()
	var file bytes.Buffer
	total := historyMaxEvents + 20
	for i := 1; i <= total; i++ {
		event := storedEvent{RunID: "r", Type: "note", Time: time.Unix(int64(i), 0).UTC(), Seq: uint64(i)}
		if i == 1 {
			event.Type = string(EventUserMessage)
			event.Time = worked
		}
		data, err := cbor.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		file.Write(data)
	}
	if err := os.WriteFile(filepath.Join(dir, eventsFile), file.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := readEvents(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(read.events) != historyMaxEvents {
		t.Fatalf("restored history len = %d, want %d so old activity was trimmed", len(read.events), historyMaxEvents)
	}
	if read.seq != uint64(total) {
		t.Fatalf("restored seq = %d, want %d", read.seq, total)
	}
	if !read.lastActive.Equal(worked) {
		t.Fatalf("restored lastActive = %v, want %v", read.lastActive, worked)
	}
	restored := &Run{info: RunInfo{Started: worked.Add(-time.Hour)}}
	restored.seed(read)
	if restored.seq != uint64(total) {
		t.Fatalf("seeded seq = %d, want %d", restored.seq, total)
	}
	if got := restored.LastActive(); !got.Equal(worked) {
		t.Fatalf("seeded LastActive = %v, want %v", got, worked)
	}
}

func BenchmarkHistoryLargeAnswer(b *testing.B) {
	chunk := Event{Type: string(agent.EventMessageChunk), Data: agent.TextChunk{Content: acp.TextBlock(strings.Repeat("x", 1<<20))}}
	for b.Loop() {
		var r Run
		r.record(chunk)
		r.record(Event{Type: "note"})
	}
}
