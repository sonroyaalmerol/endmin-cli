package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func testStyles() *Styles {
	st := NewStyles()
	return &st
}

func dialogPressKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code}
}

func dialogTypeKey(code rune, text string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Text: text}
}

func testSelector() *Selector {
	return NewSelector(testStyles(), "test", "Models", []DialogItem{
		{ID: "alpha", Label: "alpha"},
		{ID: "beta", Label: "beta", Detail: "fast"},
		{ID: "gamma", Label: "gamma"},
	}, true)
}

func TestSelectorNavigation(t *testing.T) {
	s := testSelector()
	if item, ok := s.Selected(); !ok || item.ID != "alpha" {
		t.Fatalf("selected = %#v", item)
	}
	if _, _, handled := s.update(dialogPressKey(tea.KeyDown)); !handled {
		t.Fatal("down should be handled")
	}
	if item, _ := s.Selected(); item.ID != "beta" {
		t.Fatalf("selected = %#v", item)
	}
	s.update(dialogPressKey(tea.KeyDown))
	s.update(dialogPressKey(tea.KeyDown))
	if item, _ := s.Selected(); item.ID != "alpha" {
		t.Fatalf("expected wrapping, got %#v", item)
	}
	s.update(dialogPressKey(tea.KeyUp))
	if item, _ := s.Selected(); item.ID != "gamma" {
		t.Fatalf("expected upward wrapping, got %#v", item)
	}
}

func TestSelectorFilter(t *testing.T) {
	s := testSelector()
	s.update(dialogTypeKey('b', "b"))
	s.update(dialogTypeKey('e', "e"))
	if len(s.visible) != 1 || s.visible[0].ID != "beta" {
		t.Fatalf("visible = %#v", s.visible)
	}
	s.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(s.visible) != 1 || s.visible[0].ID != "beta" {
		t.Fatalf("visible after backspace = %#v", s.visible)
	}
	s.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(s.visible) != 3 {
		t.Fatalf("visible after clearing = %#v", s.visible)
	}
}

func TestSelectorEnterAndCancel(t *testing.T) {
	s := testSelector()
	s.update(dialogPressKey(tea.KeyDown))
	item, cancel, handled := s.update(dialogPressKey(tea.KeyEnter))
	if !handled || cancel || item == nil || item.ID != "beta" {
		t.Fatalf("enter = %#v %v %v", item, cancel, handled)
	}
	item, cancel, handled = s.update(dialogPressKey(tea.KeyEscape))
	if !handled || !cancel || item != nil {
		t.Fatalf("esc = %#v %v %v", item, cancel, handled)
	}
	if action, ok := s.HandleMsg(dialogPressKey(tea.KeyEscape)).(ActionClose); !ok {
		t.Fatalf("handle esc = %#v", action)
	}
}

func TestSelectorPaging(t *testing.T) {
	items := make([]DialogItem, 0, 20)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		items = append(items, DialogItem{ID: name, Label: name})
	}
	s := NewSelector(testStyles(), "test", "pick", items, false)
	s.update(dialogPressKey(tea.KeyPgDown))
	if item, _ := s.Selected(); item.ID != "k" {
		t.Fatalf("selected after pgdown = %#v", item)
	}
	s.update(dialogPressKey(tea.KeyPgUp))
	if item, _ := s.Selected(); item.ID != "a" {
		t.Fatalf("selected after pgup = %#v", item)
	}
}

func TestSelectorView(t *testing.T) {
	s := testSelector()
	s.update(dialogPressKey(tea.KeyDown))
	view := stripped(s.Render(60))
	for _, want := range []string{"Models", "→ beta", "alpha", "↑↓ navigate · enter select · esc cancel"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
}

func TestSelectorCollapsesHints(t *testing.T) {
	s := testSelector()
	view := stripped(s.Render(30))
	if !strings.Contains(view, "↑↓ navigate") {
		t.Fatalf("view = %q", view)
	}
	if strings.Contains(view, "esc cancel") {
		t.Fatalf("view = %q, want the trailing hint dropped", view)
	}
}

func TestSelectorItemsFromStrings(t *testing.T) {
	items := DialogItemsFromStrings([]string{"/model", "/new"})
	if len(items) != 2 || items[0].Label != "/model" {
		t.Fatalf("items = %#v", items)
	}
}

func TestSelectorFilterDuplicateLabels(t *testing.T) {
	s := NewSelector(testStyles(), "test", "pick", []DialogItem{
		{ID: "a", Label: "same", Search: "alpha"},
		{ID: "b", Label: "same", Search: "beta"},
	}, true)
	s.update(dialogTypeKey('b', "b"))
	if len(s.visible) != 1 || s.visible[0].ID != "b" {
		t.Fatalf("visible = %#v", s.visible)
	}
}

func TestSelectorSetItemsKeepCursor(t *testing.T) {
	s := testSelector()
	s.SetCursorID("beta")
	s.SetItemsKeep([]DialogItem{
		{ID: "gamma", Label: "gamma"},
		{ID: "beta", Label: "beta"},
	})
	item, ok := s.Selected()
	if !ok || item.ID != "beta" {
		t.Fatalf("selected = %#v", item)
	}
}

func TestSelectorRichView(t *testing.T) {
	items := make([]DialogItem, 0, 12)
	for i := 0; i < 12; i++ {
		item := DialogItem{ID: string(rune('a' + i)), Label: string(rune('a' + i))}
		if i == 2 {
			item.Current = true
			item.Doc = "the doc line"
			item.Value = "default"
			item.Tag = "[test]"
		}
		items = append(items, item)
	}
	s := NewSelector(testStyles(), "test", "Models", items, true)
	s.SetCursorID("c")
	view := stripped(s.Render(60))
	for _, want := range []string{"→ ✓ c", "default", "[test]", "(3/12)", "the doc line", "type to search"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
}

func TestSelectorEmptyMessage(t *testing.T) {
	s := NewSelector(testStyles(), "test", "Models", nil, true)
	s.SetEmpty("no models")
	view := stripped(s.Render(60))
	if !strings.Contains(view, "no models") {
		t.Fatalf("view = %q", view)
	}
	if strings.Contains(view, "(0/0)") {
		t.Fatalf("view = %q", view)
	}
}
