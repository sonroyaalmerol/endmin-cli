package runs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
)

func chunkEvent(text string) Event {
	return Event{Type: string(agent.EventMessageChunk), SessionID: "s", Data: agent.TextChunk{Content: acp.TextBlock(text)}}
}

func TestAKeptRunReplaysEverythingItPublished(t *testing.T) {
	dir := t.TempDir()
	log, err := OpenLogAt(dir, "r", nil)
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
	case <-time.After(time.Second):
		t.Fatal("subscription got nothing")
	}
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
}

func TestARestoredRunReplaysItsWholeLogBeforeItKeepsAgain(t *testing.T) {
	dir := t.TempDir()
	log, err := OpenLogAt(dir, "r", nil)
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

	read, err := ReadEvents(dir)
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

	again, err := OpenLogAt(dir, "r", nil)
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

func TestAnIdleRunIsCompressedAndStillReadsAndGoesOn(t *testing.T) {
	agentDir := t.TempDir()
	now := time.Now()
	log, err := OpenLog(agentDir, "idle", nil)
	if err != nil {
		t.Fatal(err)
	}
	log.SetMeta(func() Meta { return Meta{ID: "idle", Updated: now} })
	var h History
	bus := pubsub.New[Event](0)
	h.StartLog(log)
	h.Publish(Event{Type: "note", Data: "kept"}, bus, true)
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(log.Dir(), eventsFile)
	tidy := func(at time.Time, running bool) {
		t.Helper()
		if removed, err := TidyKeptRuns(agentDir, at, 0, func(string) bool { return running }); err != nil || removed != 0 {
			t.Fatalf("tidy removed %d, %v", removed, err)
		}
	}
	tidy(now.Add(time.Hour), false)
	tidy(now.Add(48*time.Hour), true)
	if _, err := os.Stat(plain); err != nil {
		t.Fatalf("compressed too early: %v", err)
	}
	tidy(now.Add(48*time.Hour), false)
	if _, err := os.Stat(plain + storage.Suffix); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(plain); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the plain events are still there: %v", err)
	}
	seen := 0
	if _, err := ReadEventsWith(log.Dir(), func(Event) { seen++ }); err != nil || seen != 1 {
		t.Fatalf("read %d events, %v", seen, err)
	}
	tidy(now.Add(48*time.Hour), false)
	again, err := OpenLog(agentDir, "idle", nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.size == 0 {
		t.Fatal("the run goes on without its events")
	}
	if err := again.Close(&h, false); err != nil {
		t.Fatal(err)
	}
}

func TestReadEventsReadOnlyReadsPackedEventsWithoutUnpacking(t *testing.T) {
	dir := t.TempDir()
	log, err := OpenLogAt(dir, "r", nil)
	if err != nil {
		t.Fatal(err)
	}
	var h History
	h.StartLog(log)
	h.Publish(chunkEvent("Hello"), pubsub.New[Event](0), true)
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, eventsFile)
	if _, err := storage.Compress(plain, nil); err != nil {
		t.Fatal(err)
	}
	var got []Event
	if err := ReadEventsReadOnly(dir, func(event Event) { got = append(got, event) }); err != nil {
		t.Fatalf("ReadEventsReadOnly: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("read %d events, want 1", len(got))
	}
	if text, ok := dataAs[agent.TextChunk](got[0]); !ok || text.Content.Text != "Hello" {
		t.Fatalf("read event data = %#v, want Hello", got[0].Data)
	}
	if _, err := os.Stat(plain); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadEventsReadOnly unpacked the packed events: %v", err)
	}
	if _, err := os.Stat(plain + storage.Suffix); err != nil {
		t.Fatalf("the packed events are gone: %v", err)
	}
}

func TestReadEventsReadOnlyReadsPlainEventsAfterConcurrentUnpack(t *testing.T) {
	source := t.TempDir()
	log, err := OpenLogAt(source, "r", nil)
	if err != nil {
		t.Fatal(err)
	}
	var h History
	h.StartLog(log)
	h.Publish(chunkEvent("Hello"), pubsub.New[Event](0), true)
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
	encoded, err := os.ReadFile(filepath.Join(source, eventsFile))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	plain := filepath.Join(dir, eventsFile)
	calls := 0
	open := func(name string) (*os.File, error) {
		calls++
		if calls == 1 {
			if err := os.WriteFile(name, encoded, 0o600); err != nil {
				return nil, err
			}
			return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
		}
		return os.Open(name)
	}
	var got []Event
	if err := readEventsReadOnly(plain, open, func(event Event) { got = append(got, event) }); err != nil {
		t.Fatalf("readEventsReadOnly: %v", err)
	}
	if calls != 2 {
		t.Fatalf("opened the plain events %d times, want 2", calls)
	}
	if len(got) != 1 {
		t.Fatalf("read %d events, want 1", len(got))
	}
	if text, ok := dataAs[agent.TextChunk](got[0]); !ok || text.Content.Text != "Hello" {
		t.Fatalf("read event data = %#v, want Hello", got[0].Data)
	}
}

func TestReadEventsReadOnlyOnAMissingRunReadsNothing(t *testing.T) {
	dir := t.TempDir()
	seen := 0
	if err := ReadEventsReadOnly(dir, func(Event) { seen++ }); err != nil || seen != 0 {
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
