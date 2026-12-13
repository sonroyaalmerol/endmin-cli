package tui

import (
	"strings"
	"testing"
)

func TestMarkdownRendersAndCaches(t *testing.T) {
	md := newMarkdown(newStyles())
	first := md.render("**bold** text", 40)
	if !strings.Contains(stripped(first), "bold") {
		t.Fatalf("render = %q", stripped(first))
	}
	if _, ok := md.cache[40]; !ok {
		t.Fatal("expected a renderer cached for width 40")
	}
	md.render("other text", 40)
	if len(md.cache) != 1 {
		t.Fatalf("cache = %d entries, want 1", len(md.cache))
	}
	md.render("other text", 30)
	if len(md.cache) != 2 {
		t.Fatalf("cache = %d entries, want 2", len(md.cache))
	}
}

func TestMarkdownSmallWidths(t *testing.T) {
	md := newMarkdown(newStyles())
	for _, width := range []int{-5, 0, 1, 2, 7} {
		got := md.render("plain **text**", width)
		if !strings.Contains(stripped(got), "text") {
			t.Fatalf("width %d: render = %q", width, stripped(got))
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
	md := newMarkdown(newStyles())
	if got := md.render("  \n ", 40); got != "" {
		t.Fatalf("render = %q, want empty", got)
	}
}
