package tui

import (
	"testing"
)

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
