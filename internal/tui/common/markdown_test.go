package common

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

func TestMarkdownRendersAndCaches(t *testing.T) {
	md := NewMarkdown(styles.New())
	first := md.Render("**bold** text", 40)
	if !strings.Contains(ansi.Strip(first), "bold") {
		t.Fatalf("render = %q", ansi.Strip(first))
	}
	if _, ok := md.cache[40]; !ok {
		t.Fatal("expected a renderer cached for width 40")
	}
	md.Render("other text", 40)
	if len(md.cache) != 1 {
		t.Fatalf("cache = %d entries, want 1", len(md.cache))
	}
	md.Render("other text", 30)
	if len(md.cache) != 2 {
		t.Fatalf("cache = %d entries, want 2", len(md.cache))
	}
}

func TestMarkdownSmallWidths(t *testing.T) {
	md := NewMarkdown(styles.New())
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
	md := NewMarkdown(styles.New())
	if got := md.Render("  \n ", 40); got != "" {
		t.Fatalf("render = %q, want empty", got)
	}
}
