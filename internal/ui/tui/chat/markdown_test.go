package chat

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
)

func TestMarkdownSmallWidths(t *testing.T) {
	md := NewMarkdown(stylepkg.NewStyles())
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
	md := NewMarkdown(stylepkg.NewStyles())
	if got := md.Render("  \n ", 40); got != "" {
		t.Fatalf("render = %q, want empty", got)
	}
}
