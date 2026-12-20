package chat

import (
	"testing"
	"time"
)

type probe struct {
	*Versioned
	id      string
	text    string
	final   bool
	spins   bool
	expands bool
	renders int
	now     time.Time
}

func newProbe(id, text string) *probe {
	return &probe{Versioned: &Versioned{}, id: id, text: text}
}

func (p *probe) ID() string {
	return p.id
}

func (p *probe) Final() bool {
	return p.final
}

func (p *probe) Spinning() bool {
	return p.spins
}

func (p *probe) Advance(now time.Time) {
	p.now = now
}

func (p *probe) SetExpanded(value bool) {
	p.expands = value
}

func (p *probe) Render(width int) string {
	p.renders++
	return p.text
}

func TestRenderItemInvalidatesOnBump(t *testing.T) {
	l := NewList()
	item := newProbe("a", "one")
	l.RenderItem(80, item)
	item.text = "two"
	if got := l.RenderItem(80, item); got != "one" {
		t.Fatalf("render = %q, want the cached value", got)
	}
	item.Bump()
	if got := l.RenderItem(80, item); got != "two" {
		t.Fatalf("render = %q, want the bumped value", got)
	}
}

func TestDropPrefixEvictsMemo(t *testing.T) {
	l := NewList()
	item := newProbe("a", "one")
	l.Append(item)
	l.RenderItem(80, item)
	if len(l.memo) != 1 {
		t.Fatalf("memo = %d, want 1", len(l.memo))
	}
	dropped := l.DropPrefix(1)
	if len(dropped) != 1 || dropped[0] != item {
		t.Fatalf("dropped = %v", dropped)
	}
	if len(l.memo) != 0 {
		t.Fatalf("memo = %d, want 0", len(l.memo))
	}
	l.Append(item)
	l.RenderItem(80, item)
	if item.renders != 2 {
		t.Fatalf("renders = %d, want 2", item.renders)
	}
	if got, ok := l.Get("a"); !ok || got != item {
		t.Fatalf("get = %v, %v", got, ok)
	}
}

func TestDropRangeClampsTheBounds(t *testing.T) {
	l := NewList()
	first := newProbe("a", "one")
	l.Append(first)
	l.Append(newProbe("b", "two"))
	if dropped := l.DropRange(-3, 1); len(dropped) != 1 || dropped[0] != first {
		t.Fatalf("dropped = %v", dropped)
	}
	if dropped := l.DropRange(0, 0); dropped != nil {
		t.Fatalf("dropped = %v, want nil", dropped)
	}
	if dropped := l.DropRange(10, 2); dropped != nil {
		t.Fatalf("dropped = %v, want nil", dropped)
	}
	if l.Len() != 1 {
		t.Fatalf("len = %d", l.Len())
	}
	if dropped := l.DropRange(0, 99); len(dropped) != 1 {
		t.Fatalf("dropped = %v, want the clamped tail", dropped)
	}
	if l.Len() != 0 {
		t.Fatalf("len = %d", l.Len())
	}
}

func TestUpsertReplacesInPlace(t *testing.T) {
	l := NewList()
	first := newProbe("a", "one")
	second := newProbe("b", "two")
	l.Append(first)
	l.Append(second)
	replacement := newProbe("a", "three")
	got := l.Upsert("a", func() ListItem { return replacement })
	if got != replacement {
		t.Fatalf("upsert returned %v", got)
	}
	items := l.Items()
	if len(items) != 2 || items[0] != replacement || items[1] != second {
		t.Fatalf("items = %v", items)
	}
	fresh := newProbe("c", "four")
	l.Upsert("c", func() ListItem { return fresh })
	if l.Len() != 3 || l.Last() != fresh {
		t.Fatalf("len = %d", l.Len())
	}
}

func TestTruncateKeepsHead(t *testing.T) {
	l := NewList()
	first := newProbe("a", "one")
	second := newProbe("b", "two")
	third := newProbe("c", "three")
	l.Append(first)
	l.Append(second)
	l.Append(third)
	l.RenderItem(80, third)
	l.Truncate(2)
	items := l.Items()
	if len(items) != 2 || items[0] != first || items[1] != second {
		t.Fatalf("items = %v", items)
	}
	if _, ok := l.Get("c"); ok {
		t.Fatal("the truncated item is still indexed")
	}
	if len(l.memo) != 0 {
		t.Fatalf("memo = %d, want the dropped tail evicted", len(l.memo))
	}
	if got, ok := l.Get("a"); !ok || got != first {
		t.Fatalf("get a = %v, %v", got, ok)
	}
}

func TestRenderJoinsItems(t *testing.T) {
	l := NewList()
	l.Append(newProbe("a", "one"))
	l.Append(newProbe("b", "two"))
	l.Append(newProbe("c", ""))
	if got := l.Render(80); got != "one\n\ntwo" {
		t.Fatalf("render = %q", got)
	}
}

func TestZeroValueListWorks(t *testing.T) {
	var l List
	l.Append(newProbe("a", "one"))
	if l.Len() != 1 {
		t.Fatal("append on the zero value failed")
	}
	if got := l.Render(80); got != "one" {
		t.Fatalf("render = %q", got)
	}
}
