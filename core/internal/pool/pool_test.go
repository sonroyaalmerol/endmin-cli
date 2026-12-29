package pool

import (
	"slices"
	"testing"
)

type entry struct{ name string }

func TestAnEntryIsListedOnceUnderAllItsKeys(t *testing.T) {
	var p Pool[*entry]
	first := &entry{"first"}
	p.Add("primary", first)
	p.Add("primary", &entry{"late"})
	same := func(e *entry) bool { return e == first }
	never := func() *entry { t.Fatal("made an entry the pool has"); return nil }
	if got := p.Ensure("primary", same, never); got != first {
		t.Fatalf("primary = %v, want the entry that came first", got)
	}
	if got := p.Ensure("reported", same, never); got != first {
		t.Fatalf("reported = %v, want the entry known to be the same", got)
	}
	second := p.Ensure("other", func(*entry) bool { return false }, func() *entry { return &entry{"second"} })
	if got := p.All(); !slices.Equal(got, []*entry{first, second}) {
		t.Fatalf("all = %v, want both once, in order", got)
	}
	p.Reset()
	if len(p.All()) != 0 || p.Get("primary") != nil {
		t.Fatal("the pool kept entries after a reset")
	}
}
