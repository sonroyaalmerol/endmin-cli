package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

func typeKey(code rune, text string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Text: text}
}

func ctrlKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Mod: tea.ModCtrl}
}

func TestEditorTypesAndNewlines(t *testing.T) {
	e := newEditor(80, newStyles())
	e.focus()
	e.update(typeKey('a', "a"))
	e.update(ctrlKey('j'))
	e.update(typeKey('b', "b"))
	if got := e.value(); got != "a\nb" {
		t.Fatalf("value = %q, want a\\nb", got)
	}
	e.update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	if got := e.value(); got != "a\nb\n" {
		t.Fatalf("shift+enter value = %q", got)
	}
}

func TestEditorViewUsesGutter(t *testing.T) {
	for _, width := range []int{20, 40, 120} {
		e := newEditor(width, newStyles())
		e.focus()
		check := func(name, view string) {
			assertFits(t, fmt.Sprintf("editor-%s-%d", name, width), view, width)
			for i, line := range strings.Split(view, "\n") {
				if !strings.HasPrefix(line, strings.Repeat(" ", styles.Gutter)) {
					t.Fatalf("editor %s width %d line %d = %q, want the gutter prefix", name, width, i+1, line)
				}
			}
		}
		st := newStyles()
		check("empty", e.view(st, ""))
		e.setValue("hello\nworld")
		check("value", e.view(st, ""))
		e.mask = true
		e.setValue("secret")
		check("masked", e.view(st, ""))
	}
}

func TestEditorCursorOffset(t *testing.T) {
	e := newEditor(80, newStyles())
	e.focus()
	e.setValue("ab\ncd")
	if got := e.cursorOffset(); got != 5 {
		t.Fatalf("cursorOffset = %d, want 5", got)
	}
	e.setValue("héllo")
	if got := e.cursorOffset(); got != len("héllo") {
		t.Fatalf("cursorOffset = %d, want %d", got, len("héllo"))
	}
}

func TestEditorKillAndYank(t *testing.T) {
	e := newEditor(80, newStyles())
	e.focus()
	e.setValue("hello")
	e.update(ctrlKey('u'))
	if e.value() != "" {
		t.Fatalf("value after ctrl+u = %q", e.value())
	}
	e.update(ctrlKey('y'))
	if e.value() != "hello" {
		t.Fatalf("value after ctrl+y = %q", e.value())
	}
}

func TestEditorHistory(t *testing.T) {
	e := newEditor(80, newStyles())
	e.focus()
	e.pushHistory("first")
	e.pushHistory("second")
	if !e.prevHistory() {
		t.Fatal("expected prevHistory to handle the key")
	}
	if e.value() != "second" {
		t.Fatalf("value = %q, want second", e.value())
	}
	e.prevHistory()
	if e.value() != "first" {
		t.Fatalf("value = %q, want first", e.value())
	}
	e.nextHistory()
	if e.value() != "second" {
		t.Fatalf("value = %q, want second", e.value())
	}
	e.nextHistory()
	if e.value() != "" {
		t.Fatalf("value = %q, want the restored draft", e.value())
	}
}

func TestEditorHistoryTriggers(t *testing.T) {
	e := newEditor(80, newStyles())
	e.focus()
	if !e.atFirstLine() || !e.atLastLine() {
		t.Fatal("an empty editor is both the first and last line")
	}
	e.setValue("a\nb")
	if e.atFirstLine() {
		t.Fatal("multi-line value should not be on the first line")
	}
}

func TestRemovedText(t *testing.T) {
	cases := []struct {
		before string
		after  string
		want   string
		ok     bool
	}{
		{"hello", "", "hello", true},
		{"hello world", "hello ", "world", true},
		{"hello", "hell", "o", true},
		{"hello", "hello", "", false},
		{"abc", "axc", "b", true},
	}
	for _, tc := range cases {
		got, ok := removedText(tc.before, tc.after)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("removedText(%q, %q) = %q, %v", tc.before, tc.after, got, ok)
		}
	}
}

func TestEditorCommand(t *testing.T) {
	t.Setenv("VISUAL", "code -w")
	t.Setenv("EDITOR", "vim")
	if got := editorCommand(); got != "code -w" {
		t.Fatalf("editorCommand = %q", got)
	}
	t.Setenv("VISUAL", "")
	if got := editorCommand(); got != "vim" {
		t.Fatalf("editorCommand = %q", got)
	}
	t.Setenv("EDITOR", "")
	if got := editorCommand(); got != defaultEditorCommand {
		t.Fatalf("editorCommand = %q", got)
	}
}
