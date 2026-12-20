package runs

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
	var h History
	total := historyMaxEvents + 25
	for i := 1; i <= total; i++ {
		h.record(Event{Type: "note", Seq: uint64(i)})
	}
	if len(h.events) != historyMaxEvents {
		t.Fatalf("history len = %d, want %d events", len(h.events), historyMaxEvents)
	}
	if h.events[0].Seq != uint64(total-historyMaxEvents+1) {
		t.Fatalf("oldest kept seq = %d, want %d", h.events[0].Seq, total-historyMaxEvents+1)
	}
	if h.events[len(h.events)-1].Seq != uint64(total) {
		t.Fatalf("newest kept seq = %d, want %d", h.events[len(h.events)-1].Seq, total)
	}
}

func TestHistoryTrimsToByteBudget(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), historyMaxBytes/4)
	var h History
	for i := 1; i <= 4; i++ {
		h.record(Event{Type: "note", Seq: uint64(i), Data: cbor.Raw(append([]byte(nil), payload...))})
	}
	if len(h.events) != 3 {
		t.Fatalf("history len = %d, want 3 events within the byte budget", len(h.events))
	}
	if h.events[0].Seq != 2 || h.events[2].Seq != 4 {
		t.Fatalf("kept seqs = %d..%d, want 2..4", h.events[0].Seq, h.events[2].Seq)
	}
	if h.bytes > historyMaxBytes {
		t.Fatalf("historyBytes = %d, want at most %d", h.bytes, historyMaxBytes)
	}
}

func TestHistoryKeepsAnEventThatAloneExceedsTheByteBudget(t *testing.T) {
	var h History
	huge := cbor.Raw(bytes.Repeat([]byte("a"), historyMaxBytes+1))
	h.record(Event{Type: "note", Seq: 1, Data: huge})
	if len(h.events) != 1 || h.events[0].Seq != 1 {
		t.Fatalf("history = %+v, want the single oversized event kept", h.events)
	}
}

func TestHistoryChargesUserImagesToTheByteBudget(t *testing.T) {
	var h History
	h.record(Event{Type: "note", Seq: 1})
	h.record(Event{Type: "user_images", Seq: 2, Data: UserImagesData{Images: []ImageData{{MediaType: "image/png", Data: strings.Repeat("a", historyMaxBytes)}}}})
	if len(h.events) != 1 {
		t.Fatalf("history length = %d, want 1 because the user images exceed the byte budget", len(h.events))
	}
	if h.events[0].Seq != 2 {
		t.Fatalf("history first seq = %d, want 2", h.events[0].Seq)
	}
}

func TestHistoryStretchAccountingStaysExact(t *testing.T) {
	var h History
	chunk := func(seq uint64, text string) Event {
		return Event{
			Type: string(agent.EventMessageChunk),
			Data: agent.TextChunk{Content: acp.TextBlock(text)},
			Seq:  seq,
		}
	}
	h.record(chunk(1, "Hel"))
	started := eventBytes(h.events[0])
	if h.bytes != started {
		t.Fatalf("historyBytes after first chunk = %d, want %d", h.bytes, started)
	}
	h.record(chunk(2, "lo"))
	if len(h.events) != 1 {
		t.Fatalf("history len = %d, want 1 joined stretch", len(h.events))
	}
	if want := started + len("lo"); h.bytes != want {
		t.Fatalf("historyBytes while stretching = %d, want %d", h.bytes, want)
	}
	h.record(Event{Type: "note", Seq: 3})
	completed := eventBytes(h.events[0]) + eventBytes(h.events[1])
	if h.bytes != completed {
		t.Fatalf("historyBytes after closing stretch = %d, want %d", h.bytes, completed)
	}
}

func TestHistoryReleasesTrimmedEventsFromBackingArray(t *testing.T) {
	var h History
	h.storage = make([]Event, historyMaxEvents+8)
	h.events = h.storage[:0]
	for i := 1; i <= historyMaxEvents; i++ {
		h.record(Event{Type: "old", Seq: uint64(i), Data: Widget{Lines: []string{"stale"}}})
	}
	backing := h.events[:cap(h.events)]
	h.record(Event{Type: "new", Seq: historyMaxEvents + 1})
	if len(h.events) != historyMaxEvents {
		t.Fatalf("history len = %d, want %d", len(h.events), historyMaxEvents)
	}
	if h.events[0].Seq != 2 || h.events[len(h.events)-1].Seq != historyMaxEvents+1 {
		t.Fatalf("kept seqs = %d..%d, want 2..%d", h.events[0].Seq, h.events[len(h.events)-1].Seq, historyMaxEvents+1)
	}
	if backing[0].Type != "" || backing[0].Data != nil {
		t.Fatalf("evicted slot still holds %+v", backing[0])
	}
	for i := len(h.events) + 1; i < len(backing); i++ {
		if backing[i].Type != "" || backing[i].Data != nil {
			t.Fatalf("backing slot %d still holds %+v", i, backing[i])
		}
	}
}

func TestHistoryReleasesWholePrefixWhenMostEventsAreDropped(t *testing.T) {
	var h History
	h.storage = make([]Event, 8)
	h.events = h.storage[:0]
	for i := 1; i <= 4; i++ {
		h.record(Event{Type: "old", Seq: uint64(i), Data: Widget{Lines: []string{"stale"}}})
	}
	backing := h.events[:cap(h.events)]
	huge := cbor.Raw(bytes.Repeat([]byte("a"), historyMaxBytes+1))
	h.record(Event{Type: "new", Seq: 5, Data: huge})
	if len(h.events) != 1 || h.events[0].Seq != 5 {
		t.Fatalf("history = %+v, want only the oversized newest event", h.events)
	}
	for i := 0; i < 4; i++ {
		if backing[i].Type != "" || backing[i].Data != nil {
			t.Fatalf("dropped backing slot %d still holds %+v", i, backing[i])
		}
	}
}

func TestRestoredHistoryKeepsTheSameTailAsLiveHistory(t *testing.T) {
	dir := t.TempDir()
	total := 3 * historyMaxEvents
	var file bytes.Buffer
	var live History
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
	restored, err := ReadEvents(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(live.events) != historyMaxEvents {
		t.Fatalf("live history len = %d, want %d before comparing tails", len(live.events), historyMaxEvents)
	}
	if len(restored.Events) != len(live.events) {
		t.Fatalf("restored history len = %d, want %d", len(restored.Events), len(live.events))
	}
	for i := range live.events {
		if want := uint64(total - historyMaxEvents + i + 1); live.events[i].Seq != want {
			t.Fatalf("live event %d seq = %d, want %d", i, live.events[i].Seq, want)
		}
		if restored.Events[i].Seq != live.events[i].Seq {
			t.Fatalf("restored event %d seq = %d, want %d", i, restored.Events[i].Seq, live.events[i].Seq)
		}
	}
}

func TestLiveActivitySurvivesHistoryTrimming(t *testing.T) {
	worked := time.Date(2026, 12, 17, 20, 12, 0, 0, time.UTC)
	var live History
	live.record(Event{Type: string(EventUserMessage), Time: worked.Add(-time.Minute), Seq: 1})
	live.record(Event{Type: string(agent.EventTurnEnd), Time: worked, Seq: 2})
	for i := 3; i <= historyMaxEvents+50; i++ {
		live.record(Event{Type: "note", Seq: uint64(i)})
	}
	if len(live.events) != historyMaxEvents {
		t.Fatalf("live history len = %d, want %d", len(live.events), historyMaxEvents)
	}
	if got := live.LastActive(worked.Add(-time.Hour)); !got.Equal(worked) {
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
	read, err := ReadEvents(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Events) != historyMaxEvents {
		t.Fatalf("restored history len = %d, want %d so old activity was trimmed", len(read.Events), historyMaxEvents)
	}
	if read.Seq != uint64(total) {
		t.Fatalf("restored seq = %d, want %d", read.Seq, total)
	}
	if !read.LastActive.Equal(worked) {
		t.Fatalf("restored lastActive = %v, want %v", read.LastActive, worked)
	}
	restored := &History{}
	restored.Seed(read)
	if restored.seq != uint64(total) {
		t.Fatalf("seeded seq = %d, want %d", restored.seq, total)
	}
	if got := restored.LastActive(worked.Add(-time.Hour)); !got.Equal(worked) {
		t.Fatalf("seeded LastActive = %v, want %v", got, worked)
	}
}

func BenchmarkHistoryLargeAnswer(b *testing.B) {
	chunk := Event{Type: string(agent.EventMessageChunk), Data: agent.TextChunk{Content: acp.TextBlock(strings.Repeat("x", 1<<20))}}
	for b.Loop() {
		var h History
		h.record(chunk)
		h.record(Event{Type: "note"})
	}
}

func BenchmarkHistoryFullWindow(b *testing.B) {
	var h History
	for i := 0; i < historyMaxEvents; i++ {
		h.record(Event{Type: "note", Seq: uint64(i + 1)})
	}
	seq := uint64(historyMaxEvents)
	b.ReportAllocs()
	for b.Loop() {
		seq++
		h.record(Event{Type: "note", Seq: seq})
	}
}
