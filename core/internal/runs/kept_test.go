package runs

import (
	"fmt"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
)

func chunkEvent(text string) Event {
	return Event{Type: string(agent.EventMessageChunk), SessionID: "s", Data: agent.TextChunk{Content: acp.TextBlock(text)}}
}

func TestAKeptRunReplaysEverythingItPublished(t *testing.T) {
	dir := t.TempDir()
	log, err := OpenLogAt(dir, "r", "", nil)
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
	log, err := OpenLogAt(dir, "r", "", nil)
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

	again, err := OpenLogAt(dir, "r", "", nil)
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
