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

func TestPagesEvictOldestOverTheByteCap(t *testing.T) {
	h := &Host{}
	for range 4 {
		h.pages.keep(strings.Repeat("a", 800<<10))
	}
	tool := readMoreTool(h)
	if h.pages.bytes > keptPageBytes {
		t.Fatalf("kept bytes = %d, want at most %d", h.pages.bytes, keptPageBytes)
	}
	if len(h.pages.parts) != 2 || len(h.pages.order) != 2 {
		t.Fatalf("kept results = %d, order = %d, want 2", len(h.pages.parts), len(h.pages.order))
	}
	for _, id := range []string{"r1", "r2"} {
		if _, err := tool.Run(t.Context(), json.RawMessage(fmt.Sprintf(`{"id":%q,"part":2}`, id))); err == nil {
			t.Fatalf("%s was kept over the byte cap", id)
		}
	}
	next, err := tool.Run(t.Context(), json.RawMessage(`{"id":"r4","part":2}`))
	if err != nil {
		t.Fatalf("newest result is gone: %v", err)
	}
	if !strings.Contains(next, "[Part 2 of ") {
		t.Fatalf("part 2 = %q, want the next part note", next[:min(len(next), 80)])
	}
}

func TestASingleResultOverTheByteCapStaysReadable(t *testing.T) {
	h := &Host{}
	h.pages.keep(strings.Repeat("a", keptPageBytes+pageBytes))
	tool := readMoreTool(h)
	if _, ok := h.pages.parts["r1"]; !ok {
		t.Fatal("the only kept result was evicted")
	}
	if h.pages.bytes <= keptPageBytes {
		t.Fatalf("kept bytes = %d, want more than %d to exercise the cap", h.pages.bytes, keptPageBytes)
	}
	next, err := tool.Run(t.Context(), json.RawMessage(`{"id":"r1","part":2}`))
	if err != nil {
		t.Fatalf("the only kept result is unreadable: %v", err)
	}
	if !strings.Contains(next, "[Part 2 of ") {
		t.Fatalf("part 2 = %q, want the next part note", next[:min(len(next), 80)])
	}
}

func TestPagesKeepsAtMostKeptResults(t *testing.T) {
	h := &Host{}
	for range keptResults + 1 {
		h.pages.keep(strings.Repeat("a", pageBytes+1))
	}
	tool := readMoreTool(h)
	if len(h.pages.parts) != keptResults || len(h.pages.order) != keptResults {
		t.Fatalf("kept results = %d, order = %d, want %d", len(h.pages.parts), len(h.pages.order), keptResults)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"id":"r1","part":2}`)); err == nil {
		t.Fatal("oldest result was kept over the count cap")
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(fmt.Sprintf(`{"id":"r%d","part":2}`, keptResults+1))); err != nil {
		t.Fatalf("newest result is gone: %v", err)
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
