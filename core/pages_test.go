package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A long result comes in parts, each small enough for agy to show, and
// together all of it.
func TestALongResultComesInParts(t *testing.T) {
	var text strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&text, "line %d of the plan, with some words to make it long\n", i)
	}
	h := &Host{}
	first := h.pages.keep(text.String())
	tool := readMoreTool(h)
	got, at := "", first
	for part := 2; ; part++ {
		body, note, ok := strings.Cut(at, "\n\n[Part ")
		if !ok {
			t.Fatalf("part %d has no note", part-1)
		}
		if len(at) > 10240 {
			t.Fatalf("part %d is %d bytes", part-1, len(at))
		}
		got += body
		if strings.Contains(note, "it ends here") {
			break
		}
		next, err := tool.Run(t.Context(), json.RawMessage(fmt.Sprintf(`{"id":"r1","part":%d}`, part)))
		if err != nil {
			t.Fatal(err)
		}
		at = next
	}
	if got != text.String() {
		t.Fatal("the parts are not the whole")
	}
	if short := h.pages.keep("short"); short != "short" {
		t.Fatalf("a short result was cut: %q", short)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"id":"r9","part":2}`)); err == nil {
		t.Error("a result that is gone was read")
	}
}

// A turn that handed off is not cancelled, which an agent would show as a
// failed handoff; what it still calls is refused, and only a model that
// does not stop is cancelled.
func TestAHandedOffTurnEndsByItself(t *testing.T) {
	f := newFixture(t, nil)
	h := f.host
	if text, ended := h.pastEnd(); ended || text != "" {
		t.Fatal("a turn that did not hand off is ended")
	}
	h.queue.setTerminate()
	for call := 1; call <= 2; call++ {
		if text, ended := h.pastEnd(); !ended || !strings.Contains(text, "End your turn") {
			t.Fatalf("call %d after the handoff: %q", call, text)
		}
	}
	if !h.queue.takeTerminate() {
		t.Fatal("the turn does not end as handed off")
	}
	if _, ended := h.pastEnd(); ended {
		t.Fatal("the next turn is refused too")
	}
}
