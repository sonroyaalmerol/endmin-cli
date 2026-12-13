package dialog

import (
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

var ansiPattern = regexp.MustCompile("\\x1b\\[[0-9;?]*[a-zA-Z]")

func stripped(s string) string {
	return ansiPattern.ReplaceAllString(s, "")
}

func testStyles() *styles.Styles {
	st := styles.New()
	return &st
}

func pressKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code}
}

func typeKey(code rune, text string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Text: text}
}

func testSelector() *Selector {
	return NewSelector(testStyles(), "test", "Models", []Item{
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
	if _, _, handled := s.update(pressKey(tea.KeyDown)); !handled {
		t.Fatal("down should be handled")
	}
	if item, _ := s.Selected(); item.ID != "beta" {
		t.Fatalf("selected = %#v", item)
	}
	s.update(pressKey(tea.KeyDown))
	s.update(pressKey(tea.KeyDown))
	if item, _ := s.Selected(); item.ID != "alpha" {
		t.Fatalf("expected wrapping, got %#v", item)
	}
	s.update(pressKey(tea.KeyUp))
	if item, _ := s.Selected(); item.ID != "gamma" {
		t.Fatalf("expected upward wrapping, got %#v", item)
	}
}

func TestSelectorFilter(t *testing.T) {
	s := testSelector()
	s.update(typeKey('b', "b"))
	s.update(typeKey('e', "e"))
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
	s.update(pressKey(tea.KeyDown))
	item, cancel, handled := s.update(pressKey(tea.KeyEnter))
	if !handled || cancel || item == nil || item.ID != "beta" {
		t.Fatalf("enter = %#v %v %v", item, cancel, handled)
	}
	item, cancel, handled = s.update(pressKey(tea.KeyEscape))
	if !handled || !cancel || item != nil {
		t.Fatalf("esc = %#v %v %v", item, cancel, handled)
	}
	if action, ok := s.HandleMsg(pressKey(tea.KeyEscape)).(ActionClose); !ok {
		t.Fatalf("handle esc = %#v", action)
	}
}

func TestSelectorPaging(t *testing.T) {
	items := make([]Item, 0, 20)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		items = append(items, Item{ID: name, Label: name})
	}
	s := NewSelector(testStyles(), "test", "pick", items, false)
	s.update(pressKey(tea.KeyPgDown))
	if item, _ := s.Selected(); item.ID != "k" {
		t.Fatalf("selected after pgdown = %#v", item)
	}
	s.update(pressKey(tea.KeyPgUp))
	if item, _ := s.Selected(); item.ID != "a" {
		t.Fatalf("selected after pgup = %#v", item)
	}
}

func TestSelectorView(t *testing.T) {
	s := testSelector()
	s.update(pressKey(tea.KeyDown))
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
	items := ItemsFromStrings([]string{"/model", "/new"})
	if len(items) != 2 || items[0].Label != "/model" {
		t.Fatalf("items = %#v", items)
	}
}

func TestSelectorFilterDuplicateLabels(t *testing.T) {
	s := NewSelector(testStyles(), "test", "pick", []Item{
		{ID: "a", Label: "same", Search: "alpha"},
		{ID: "b", Label: "same", Search: "beta"},
	}, true)
	s.update(typeKey('b', "b"))
	if len(s.visible) != 1 || s.visible[0].ID != "b" {
		t.Fatalf("visible = %#v", s.visible)
	}
}

func TestSelectorSetItemsKeepCursor(t *testing.T) {
	s := testSelector()
	s.SetCursorID("beta")
	s.SetItemsKeep([]Item{
		{ID: "gamma", Label: "gamma"},
		{ID: "beta", Label: "beta"},
	})
	item, ok := s.Selected()
	if !ok || item.ID != "beta" {
		t.Fatalf("selected = %#v", item)
	}
}

func TestSelectorRichView(t *testing.T) {
	items := make([]Item, 0, 12)
	for i := 0; i < 12; i++ {
		item := Item{ID: string(rune('a' + i)), Label: string(rune('a' + i))}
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
