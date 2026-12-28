package runs

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
)

func chunkEvent(text string) Event {
	return Event{Type: string(agent.EventMessageChunk), SessionID: "s", Data: agent.TextChunk{Content: acp.TextBlock(text)}}
}

func TestAKeptRunReplaysEverythingItPublished(t *testing.T) {
	dir := t.TempDir()
	log, err := OpenLog(dir, "r", nil)
	if err != nil {
		t.Fatal(err)
	}
	var h History
	bus := pubsub.New[Event](0)
	h.Publish(Event{Type: string(EventUserMessage), Data: "first"}, bus, true)
	h.StartLog(log)
	total := 3 * historyMaxEvents
	for i := range total {
		h.Publish(Event{Type: "note", Data: fmt.Sprint(i)}, bus, true)
	}
	h.Publish(chunkEvent("Hel"), bus, true)
	if err := log.Flush(&h, true); err != nil {
		t.Fatal(err)
	}
	h.Publish(chunkEvent("lo"), bus, true)

	events, sub := h.Attach(bus)
	defer sub.Unsubscribe()
	if want := total + 2; len(events) != want {
		t.Fatalf("replayed %d events, want %d", len(events), want)
	}
	if events[0].Type != string(EventUserMessage) {
		t.Fatalf("first replayed = %+v, want the first message", events[0])
	}
	for i, event := range events {
		if event.Seq != uint64(i+1) && i < len(events)-1 {
			t.Fatalf("event %d seq = %d, want %d", i, event.Seq, i+1)
		}
	}
	last := events[len(events)-1]
	if text, _ := streamedText(last); text != "Hello" || last.Seq != uint64(total+3) {
		t.Fatalf("last = %q seq %d, want the answer joined across the flush", text, last.Seq)
	}

	h.Publish(Event{Type: "after"}, bus, true)
	select {
	case event := <-sub.Events():
		if event.Type != "after" {
			t.Fatalf("subscription got %+v first, want the event after attaching", event)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("subscription got nothing")
	}
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
}

func TestARestoredRunReplaysItsWholeLogBeforeItKeepsAgain(t *testing.T) {
	dir := t.TempDir()
	log, err := OpenLog(dir, "r", nil)
	if err != nil {
		t.Fatal(err)
	}
	var before History
	bus := pubsub.New[Event](0)
	before.StartLog(log)
	for i := range 2 * historyMaxEvents {
		before.Publish(Event{Type: "note", Data: fmt.Sprint(i)}, bus, true)
	}
	if err := log.Close(&before, false); err != nil {
		t.Fatal(err)
	}

	read, err := ReadEvents(dir, "r")
	if err != nil {
		t.Fatal(err)
	}
	var h History
	h.Seed(read)
	h.Publish(Event{Type: "restored"}, bus, true)
	events, sub := h.Attach(bus)
	sub.Unsubscribe()
	if want := 2*historyMaxEvents + 1; len(events) != want || events[want-1].Type != "restored" {
		t.Fatalf("replayed %d events ending %+v, want %d ending with the restore", len(events), events[len(events)-1], want)
	}

	again, err := OpenLog(dir, "r", nil)
	if err != nil {
		t.Fatal(err)
	}
	h.StartLog(again)
	h.Publish(Event{Type: "later"}, bus, true)
	events, sub = h.Attach(bus)
	sub.Unsubscribe()
	if want := 2*historyMaxEvents + 2; len(events) != want || events[want-2].Type != "restored" || events[want-1].Type != "later" {
		t.Fatalf("replayed %d events, want %d ending with the restore and what came after", len(events), want)
	}
	if err := again.Close(&h, false); err != nil {
		t.Fatal(err)
	}
}

func keptRun(t *testing.T, agentDir, id string, updated time.Time, data string) {
	t.Helper()
	log, err := OpenLog(agentDir, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	var h History
	h.StartLog(log)
	h.Publish(Event{Type: "note", Data: data}, pubsub.New[Event](0), true)
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
	meta, err := cbor.Marshal(Meta{ID: id, Title: id, Updated: updated})
	if err != nil {
		t.Fatal(err)
	}
	streams, err := open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	err = streams.Update(func(w stream.Writer) error { return w.SetMeta(streamID(id), meta) })
	if err := errors.Join(err, streams.Close()); err != nil {
		t.Fatal(err)
	}
}

func segmentFiles(t *testing.T, agentDir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(agentDir, "storage", "streams", "segments", "*.zst"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func heldBytes(t *testing.T, agentDir string) int64 {
	t.Helper()
	kept, err := Rotatable(agentDir, nil)
	if err != nil || len(kept) != 1 {
		t.Fatalf("rotatable = %+v, %v; want the one run", kept, err)
	}
	return kept[0].Bytes
}

func TestOnlyAnIdleRunThatIsNotRunningIsCompressed(t *testing.T) {
	agentDir := t.TempDir()
	now := time.Now()
	keptRun(t, agentDir, "idle", now, strings.Repeat("kept ", 1000))
	tidy := func(at time.Time, running bool) {
		t.Helper()
		if removed, err := TidyKeptRuns(agentDir, at, 0, func(string) bool { return running }); err != nil || removed != 0 {
			t.Fatalf("tidy removed %d, %v", removed, err)
		}
	}
	plain := heldBytes(t, agentDir)
	tidy(now.Add(time.Hour), false)
	tidy(now.Add(48*time.Hour), true)
	if got := heldBytes(t, agentDir); got != plain {
		t.Fatalf("held %d bytes, want %d: compressed too early", got, plain)
	}
	tidy(now.Add(48*time.Hour), false)
	if got := heldBytes(t, agentDir); got >= plain {
		t.Fatalf("held %d bytes, want fewer than %d after compression", got, plain)
	}
	seen := 0
	if err := ReadEventsReadOnly(agentDir, "idle", func(Event) { seen++ }); err != nil || seen != 1 {
		t.Fatalf("read %d events, %v; want the compressed one", seen, err)
	}
}

func TestARunIdleForLessThanItIsKeptStays(t *testing.T) {
	agentDir := t.TempDir()
	updated := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	keptRun(t, agentDir, "young", updated, "x")
	removed, err := TidyKeptRuns(agentDir, updated.Add(47*time.Hour-time.Second), 47*time.Hour, nil)
	if err != nil || removed != 0 {
		t.Fatalf("tidy removed %d, %v; want none before the run is as old as it is kept", removed, err)
	}
	if stored, err := StoredRuns(agentDir); err != nil || len(stored) != 1 {
		t.Fatalf("stored = %+v, %v; want the run", stored, err)
	}
}

func TestARunIdleForLongerThanItIsKeptIsForgotten(t *testing.T) {
	agentDir := t.TempDir()
	updated := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	keptRun(t, agentDir, "old", updated, "x")
	removed, err := TidyKeptRuns(agentDir, updated.Add(47*time.Hour), 47*time.Hour, nil)
	if err != nil || removed != 1 {
		t.Fatalf("tidy removed %d, %v; want 1", removed, err)
	}
	if stored, err := StoredRuns(agentDir); err != nil || len(stored) != 0 {
		t.Fatalf("stored = %+v, %v; want none", stored, err)
	}
	if _, err := ReadMeta(agentDir, "old"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("meta = %v, want not exist", err)
	}
}

func TestReadEventsReadOnlyOfAMissingStoreReadsAndCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	seen := 0
	if err := ReadEventsReadOnly(dir, "r", func(Event) { seen++ }); err != nil || seen != 0 {
		t.Fatalf("ReadEventsReadOnly = %d events, %v, want none", seen, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("ReadEventsReadOnly created %v", entries)
	}
}

func legacyRun(t *testing.T) (agentDir string, updated time.Time) {
	t.Helper()
	agentDir = t.TempDir()
	updated = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	dir := filepath.Join(agentDir, "runs", "r")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, err := cbor.Marshal(Meta{ID: "r", Title: "old", Updated: updated})
	if err != nil {
		t.Fatal(err)
	}
	event, err := cbor.Marshal(storedEvent{RunID: "r", Type: "note", Seq: 1})
	if err != nil {
		t.Fatal(err)
	}
	var packed bytes.Buffer
	zipped := gzip.NewWriter(&packed)
	if _, err := zipped.Write(append(event, event[:len(event)/2]...)); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"meta.cbor": meta, "events.cbor.gz": packed.Bytes()} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return agentDir, updated
}

func TestALegacyRunIsImportedWithItsWholeEventsAndGoesOn(t *testing.T) {
	agentDir, updated := legacyRun(t)
	stored, err := StoredRuns(agentDir)
	if err != nil || len(stored) != 1 || stored[0].Title != "old" || !stored[0].Updated.Equal(updated) {
		t.Fatalf("stored = %+v, %v; want the legacy run", stored, err)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "runs")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("legacy runs stat = %v, want them removed", err)
	}
	log, err := OpenLog(agentDir, "r", nil)
	if err != nil {
		t.Fatal(err)
	}
	var h History
	h.StartLog(log)
	h.Publish(Event{Type: "later"}, pubsub.New[Event](0), true)
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
	var types []string
	if err := ReadEventsReadOnly(agentDir, "r", func(event Event) { types = append(types, event.Type) }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(types, []string{"note", "later"}) {
		t.Fatalf("events = %q; want the whole legacy one, then the new one", types)
	}
}

func TestAnImportedLegacyRunIsPackedIntoASegment(t *testing.T) {
	agentDir := t.TempDir()
	dir := filepath.Join(agentDir, "runs", "r")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	event, err := cbor.Marshal(storedEvent{RunID: "r", Type: "note", Seq: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.cbor"), event, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := StoredRuns(agentDir); err != nil {
		t.Fatal(err)
	}
	if files := segmentFiles(t, agentDir); len(files) == 0 {
		t.Fatal("no segment, want the imported events compressed")
	}
}

func TestReplayingAKeptRunDoesNotImportLegacyRuns(t *testing.T) {
	agentDir := t.TempDir()
	log, err := OpenLog(agentDir, "new", nil)
	if err != nil {
		t.Fatal(err)
	}
	var h History
	h.StartLog(log)
	h.Publish(Event{Type: "note"}, pubsub.New[Event](0), true)
	if err := log.Flush(&h, true); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(agentDir, "runs", "r", "events.cbor")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := len(h.Replay()); got != 1 {
		t.Fatalf("replayed %d events, want 1", got)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy events = %v, want a replay to leave the legacy runs alone", err)
	}
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
}

func TestReadingWithoutChangingRefusesRunsThatAreNotImported(t *testing.T) {
	agentDir, _ := legacyRun(t)
	if _, err := StoredRunsReadOnly(agentDir); !errors.Is(err, ErrNotMigrated) {
		t.Fatalf("StoredRunsReadOnly = %v, want ErrNotMigrated", err)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "runs", "r", "meta.cbor")); err != nil {
		t.Fatalf("legacy meta = %v, want it left alone", err)
	}
}

func TestClosingARunLogTwiceIsSafe(t *testing.T) {
	log, err := OpenLog(t.TempDir(), "idle", nil)
	if err != nil {
		t.Fatal(err)
	}
	var h History
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
	if err := log.Close(&h, false); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}
}
