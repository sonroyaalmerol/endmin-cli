package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func testSelector() *selector {
	return newSelector("Models", []selectorItem{
		{id: "alpha", label: "alpha"},
		{id: "beta", label: "beta", detail: "fast"},
		{id: "gamma", label: "gamma"},
	}, true)
}

func pressKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code}
}

func TestSelectorNavigation(t *testing.T) {
	s := testSelector()
	if item, ok := s.selected(); !ok || item.id != "alpha" {
		t.Fatalf("selected = %#v", item)
	}
	if _, _, handled := s.update(pressKey(tea.KeyDown)); !handled {
		t.Fatal("down should be handled")
	}
	if item, _ := s.selected(); item.id != "beta" {
		t.Fatalf("selected = %#v", item)
	}
	s.update(pressKey(tea.KeyDown))
	s.update(pressKey(tea.KeyDown))
	if item, _ := s.selected(); item.id != "alpha" {
		t.Fatalf("expected wrapping, got %#v", item)
	}
	s.update(pressKey(tea.KeyUp))
	if item, _ := s.selected(); item.id != "gamma" {
		t.Fatalf("expected upward wrapping, got %#v", item)
	}
}

func TestSelectorFilter(t *testing.T) {
	s := testSelector()
	s.update(typeKey('b', "b"))
	s.update(typeKey('e', "e"))
	if len(s.visible) != 1 || s.visible[0].id != "beta" {
		t.Fatalf("visible = %#v", s.visible)
	}
	s.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(s.visible) != 1 || s.visible[0].id != "beta" {
		t.Fatalf("visible after backspace = %#v", s.visible)
	}
	s.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(s.visible) != 3 {
		t.Fatalf("visible after clearing = %#v", s.visible)
	}
}

func TestSelectorEnterAndCancel(t *testing.T) {
	s := testSelector()
	s.update(pressKey(tea.KeyDown))
	item, cancel, handled := s.update(pressKey(tea.KeyEnter))
	if !handled || cancel || item == nil || item.id != "beta" {
		t.Fatalf("enter = %#v %v %v", item, cancel, handled)
	}
	item, cancel, handled = s.update(pressKey(tea.KeyEscape))
	if !handled || !cancel || item != nil {
		t.Fatalf("esc = %#v %v %v", item, cancel, handled)
	}
}

func TestSelectorPaging(t *testing.T) {
	items := make([]selectorItem, 0, 20)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		items = append(items, selectorItem{id: name, label: name})
	}
	s := newSelector("pick", items, false)
	s.update(pressKey(tea.KeyPgDown))
	if item, _ := s.selected(); item.id != "k" {
		t.Fatalf("selected after pgdown = %#v", item)
	}
	s.update(pressKey(tea.KeyPgUp))
	if item, _ := s.selected(); item.id != "a" {
		t.Fatalf("selected after pgup = %#v", item)
	}
}

func TestSelectorView(t *testing.T) {
	s := testSelector()
	s.update(pressKey(tea.KeyDown))
	view := stripped(s.view(40, newStyles()))
	for _, want := range []string{"Models", "→ beta", "alpha", "↑↓ navigate · enter select · esc cancel"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
}

func TestSelectorItemsFromStrings(t *testing.T) {
	items := selectorItemsFromStrings([]string{"/model", "/new"})
	if len(items) != 2 || items[0].label != "/model" {
		t.Fatalf("items = %#v", items)
	}
}

func TestSelectorFilterDuplicateLabels(t *testing.T) {
	s := newSelector("pick", []selectorItem{
		{id: "a", label: "same", search: "alpha"},
		{id: "b", label: "same", search: "beta"},
	}, true)
	s.update(typeKey('b', "b"))
	if len(s.visible) != 1 || s.visible[0].id != "b" {
		t.Fatalf("visible = %#v", s.visible)
	}
}

func TestSelectorSetItemsKeepCursor(t *testing.T) {
	s := testSelector()
	s.setCursorID("beta")
	s.setItemsKeep([]selectorItem{
		{id: "gamma", label: "gamma"},
		{id: "beta", label: "beta"},
	})
	item, ok := s.selected()
	if !ok || item.id != "beta" {
		t.Fatalf("selected = %#v", item)
	}
}

func TestSelectorRichView(t *testing.T) {
	items := make([]selectorItem, 0, 12)
	for i := 0; i < 12; i++ {
		item := selectorItem{id: string(rune('a' + i)), label: string(rune('a' + i))}
		if i == 2 {
			item.current = true
			item.doc = "the doc line"
			item.value = "default"
			item.tag = "[test]"
		}
		items = append(items, item)
	}
	s := newSelector("Models", items, true)
	s.setCursorID("c")
	view := stripped(s.view(60, newStyles()))
	for _, want := range []string{"→ ✓ c", "default", "[test]", "(3/12)", "the doc line", "type to search"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
}

func TestSelectorEmptyMessage(t *testing.T) {
	s := newSelector("Models", nil, true)
	s.empty = "no models"
	view := stripped(s.view(60, newStyles()))
	if !strings.Contains(view, "no models") {
		t.Fatalf("view = %q", view)
	}
	if strings.Contains(view, "(0/0)") {
		t.Fatalf("view = %q", view)
	}
}
