package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestMarkdownSmallWidths(t *testing.T) {
	md := NewMarkdown(NewStyles())
	for _, width := range []int{-5, 0, 1, 2, 7} {
		got := md.Render("plain **text**", width)
		if !strings.Contains(ansi.Strip(got), "text") {
			t.Fatalf("width %d: render = %q", width, ansi.Strip(got))
		}
	}
	if len(md.cache) != 1 {
		t.Fatalf("small widths should only cache the fallback width: %d", len(md.cache))
	}
	if _, ok := md.cache[80]; !ok {
		t.Fatal("expected the fallback width to be cached")
	}
}

func TestMarkdownEmpty(t *testing.T) {
	md := NewMarkdown(NewStyles())
	if got := md.Render("  \n ", 40); got != "" {
		t.Fatalf("render = %q, want empty", got)
	}
}
