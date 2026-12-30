package toolbridge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

// A long result comes in parts, each small enough for agy to show, and
// together all of it.
func TestALongResultComesInParts(t *testing.T) {
	var text strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&text, "line %d of the plan, with some words to make it long\n", i)
	}
	var pages Pages
	first := pages.Keep(text.String())
	tool := pages.ReadMoreTool()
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
		must.OK(t, err)
		at = next
	}
	if got != text.String() {
		t.Fatal("the parts are not the whole")
	}
	if short := pages.Keep("short"); short != "short" {
		t.Fatalf("a short result was cut: %q", short)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"id":"r9","part":2}`)); err == nil {
		t.Error("a result that is gone was read")
	}
}

func TestAStandingBlockStaysOnTheFirstPartOfALongResult(t *testing.T) {
	var pages Pages
	text, standing := strings.Repeat("a", pageBytes+1), strings.Repeat("s", 2000)
	first := pages.KeepWith(text, standing)
	head, _, _ := strings.Cut(first, "\n\n[Part ")
	body, found := strings.CutSuffix(head, standingSep+standing)
	if !found || len(head) > pageBytes {
		t.Fatalf("first part is %d bytes and holds the block: %v, want the block within %d", len(head), found, pageBytes)
	}
	next, err := pages.ReadMoreTool().Run(t.Context(), json.RawMessage(`{"id":"r1","part":2}`))
	must.OK(t, err)
	rest, _, _ := strings.Cut(next, "\n\n[Part ")
	if body+rest != text {
		t.Fatalf("the parts hold %d bytes of the result, want all %d", len(body+rest), len(text))
	}
}

func TestABlockThatLeavesTooLittleOfAResultDoesNotFitTheFirstPart(t *testing.T) {
	long := strings.Repeat("a", pageBytes)
	room := pageBytes - shortestFirstPart - len(standingSep)
	if !FitsFirstPart(long, strings.Repeat("s", room)) || FitsFirstPart(long, strings.Repeat("s", room+1)) {
		t.Fatalf("want a block of %d bytes to fit beside a long result and one byte more not to", room)
	}
}

func TestPagesEvictOldestOverTheByteCap(t *testing.T) {
	var pages Pages
	for range 4 {
		pages.Keep(strings.Repeat("a", 800<<10))
	}
	tool := pages.ReadMoreTool()
	if pages.bytes > keptPageBytes {
		t.Fatalf("kept bytes = %d, want at most %d", pages.bytes, keptPageBytes)
	}
	if len(pages.parts) != 2 || len(pages.order) != 2 {
		t.Fatalf("kept results = %d, order = %d, want 2", len(pages.parts), len(pages.order))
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
	var pages Pages
	pages.Keep(strings.Repeat("a", keptPageBytes+pageBytes))
	tool := pages.ReadMoreTool()
	if _, ok := pages.parts["r1"]; !ok {
		t.Fatal("the only kept result was evicted")
	}
	if pages.bytes <= keptPageBytes {
		t.Fatalf("kept bytes = %d, want more than %d to exercise the cap", pages.bytes, keptPageBytes)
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
	var pages Pages
	for range keptResults + 1 {
		pages.Keep(strings.Repeat("a", pageBytes+1))
	}
	tool := pages.ReadMoreTool()
	if len(pages.parts) != keptResults || len(pages.order) != keptResults {
		t.Fatalf("kept results = %d, order = %d, want %d", len(pages.parts), len(pages.order), keptResults)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"id":"r1","part":2}`)); err == nil {
		t.Fatal("oldest result was kept over the count cap")
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(fmt.Sprintf(`{"id":"r%d","part":2}`, keptResults+1))); err != nil {
		t.Fatalf("newest result is gone: %v", err)
	}
}
