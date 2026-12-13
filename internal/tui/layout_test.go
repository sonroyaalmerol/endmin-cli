package tui

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

func TestVisualRows(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		width int
		want  int
	}{
		{name: "empty", text: "", width: 80, want: 1},
		{name: "short", text: "abc", width: 80, want: 1},
		{name: "exact", text: "abc", width: 3, want: 1},
		{name: "wrap", text: "abcdef", width: 3, want: 2},
		{name: "wrap partial", text: "abcdefg", width: 3, want: 3},
		{name: "wide runes", text: "你好", width: 2, want: 2},
		{name: "wide runes fit", text: "你好", width: 4, want: 1},
		{name: "ansi", text: "\x1b[31mabcdef\x1b[0m", width: 3, want: 2},
		{name: "lines", text: "a\nbb\nccc", width: 80, want: 3},
		{name: "zero width", text: "abc", width: 0, want: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := common.VisualRows(tc.text, tc.width); got != tc.want {
				t.Fatalf("common.VisualRows(%q, %d) = %d, want %d", tc.text, tc.width, got, tc.want)
			}
		})
	}
}

func TestViewIsPure(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.resize(40)
	m.height = 12
	m.relayout()
	maxHeight := m.ed.ta.MaxHeight
	first := m.View().Content
	if m.ed.ta.MaxHeight != maxHeight {
		t.Fatalf("View changed the editor MaxHeight from %d to %d", maxHeight, m.ed.ta.MaxHeight)
	}
	second := m.View().Content
	if first != second {
		t.Fatalf("View is not stable:\nfirst: %q\nsecond: %q", first, second)
	}
}
