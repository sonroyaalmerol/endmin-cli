package common

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

func TestFillLineReappliesBackground(t *testing.T) {
	st := styles.New()
	prefix, suffix := BgCodes(st.Chat.UserMessage)
	if prefix == "" {
		t.Fatal("expected a background sequence")
	}
	out := FillLine("\x1b[31mred\x1b[0m plain\x1b[m end", st.Chat.UserMessage, 30)
	if !strings.HasPrefix(out, prefix) {
		t.Fatalf("output does not start with the background: %q", out)
	}
	body := strings.TrimSuffix(out, suffix)
	rest := body
	for {
		idx := strings.Index(rest, "\x1b[0m")
		if idx < 0 {
			break
		}
		rest = rest[idx+len("\x1b[0m"):]
		if !strings.HasPrefix(rest, prefix) {
			t.Fatalf("reset without background: %q", out)
		}
	}
	rest = body
	for {
		idx := strings.Index(rest, "\x1b[m")
		if idx < 0 {
			break
		}
		rest = rest[idx+len("\x1b[m"):]
		if !strings.HasPrefix(rest, prefix) {
			t.Fatalf("reset without background: %q", out)
		}
	}
}

func TestFillLinePadsToWidth(t *testing.T) {
	st := styles.New()
	for _, width := range []int{10, 31, 80} {
		out := FillLine("hello", st.Chat.UserMessage, width)
		if got := ansi.StringWidth(out); got != width {
			t.Fatalf("width %d: got %d", width, got)
		}
	}
	block := FillBlock("one\ntwo\n", st.Chat.UserMessage, 24)
	for i, line := range strings.Split(block, "\n") {
		if got := ansi.StringWidth(line); got != 24 {
			t.Fatalf("line %d: got %d", i, got)
		}
	}
}

func TestFillLineWideRunes(t *testing.T) {
	st := styles.New()
	out := FillLine("日本語テキスト", st.Chat.UserMessage, 20)
	if got := ansi.StringWidth(out); got != 20 {
		t.Fatalf("width = %d, want 20", got)
	}
	out = FillLine(strings.Repeat("日", 30), st.Chat.UserMessage, 16)
	if got := ansi.StringWidth(out); got > 16 {
		t.Fatalf("width = %d, want at most 16", got)
	}
}

func TestWrapRowsAndVisualRows(t *testing.T) {
	lines := WrapRows("one two three four five", 10)
	for _, line := range lines {
		if got := ansi.StringWidth(line); got > 10 {
			t.Fatalf("wrapped line = %d cells", got)
		}
	}
	if got := VisualRows("abc\ndef", 40); got != 2 {
		t.Fatalf("rows = %d, want 2", got)
	}
	if got := VisualRows(strings.Repeat("x", 81), 80); got != 2 {
		t.Fatalf("rows = %d, want 2", got)
	}
}
