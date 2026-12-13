package tui

import (
	"strings"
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

func TestFramePadKeepsFrameHeight(t *testing.T) {
	layout := frameLayout{width: 80, height: 40, frame: 10}
	content := "one\ntwo\nthree\nfooter"
	padded := layout.pad(content)
	if got := common.VisualRows(padded, 80); got != layout.frame {
		t.Fatalf("padded rows = %d, want %d", got, layout.frame)
	}
	if !strings.HasSuffix(padded, content) {
		t.Fatalf("padded content does not end with the original content")
	}
}

func TestFrameConsumeShrinksToContent(t *testing.T) {
	layout := frameLayout{width: 80, height: 40, frame: 10}
	layout.consume(3, 6)
	if layout.frame != 7 {
		t.Fatalf("frame = %d, want 7", layout.frame)
	}
	layout.consume(5, 6)
	if layout.frame != 6 {
		t.Fatalf("frame = %d, want the content height 6", layout.frame)
	}
	if layout.printed != 8 {
		t.Fatalf("printed = %d, want 8", layout.printed)
	}
}

func TestFrameKeepsHeightWhenContentShrinks(t *testing.T) {
	layout := frameLayout{width: 80, height: 40, frame: 10}
	layout.fit(4)
	if layout.frame != 10 {
		t.Fatalf("frame = %d, want 10", layout.frame)
	}
}

func TestFrameResizeClamps(t *testing.T) {
	layout := frameLayout{width: 80, height: 40, frame: 30, printed: 50}
	layout.resize(20)
	if layout.frame != 20 {
		t.Fatalf("frame = %d, want 20", layout.frame)
	}
}

func TestFrameResizeReanchors(t *testing.T) {
	layout := frameLayout{width: 80, height: 10, frame: 10, printed: 5}
	layout.resize(20)
	if layout.frame != 15 {
		t.Fatalf("frame = %d, want 15", layout.frame)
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
