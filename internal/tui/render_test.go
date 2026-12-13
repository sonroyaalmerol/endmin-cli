package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestFillLineReappliesBackground(t *testing.T) {
	st := newStyles()
	prefix, suffix := bgCodes(st.userMessage)
	if prefix == "" {
		t.Fatal("expected a background sequence")
	}
	out := fillLine("\x1b[31mred\x1b[0m plain\x1b[m end", st.userMessage, 30)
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
	st := newStyles()
	for _, width := range []int{10, 31, 80} {
		out := fillLine("hello", st.userMessage, width)
		if got := ansi.StringWidth(out); got != width {
			t.Fatalf("width %d: got %d", width, got)
		}
	}
	block := fillBlock("one\ntwo\n", st.userMessage, 24)
	for i, line := range strings.Split(block, "\n") {
		if got := ansi.StringWidth(line); got != 24 {
			t.Fatalf("line %d: got %d", i, got)
		}
	}
}

func TestFillLineWideRunes(t *testing.T) {
	st := newStyles()
	out := fillLine("日本語テキスト", st.userMessage, 20)
	if got := ansi.StringWidth(out); got != 20 {
		t.Fatalf("width = %d, want 20", got)
	}
	out = fillLine(strings.Repeat("日", 30), st.userMessage, 16)
	if got := ansi.StringWidth(out); got > 16 {
		t.Fatalf("width = %d, want at most 16", got)
	}
}

func TestTranscriptUserMessageFillsWidth(t *testing.T) {
	tr := newTestTranscript()
	tr.setSize(40)
	tr.pushUser("i need you to check for bugs")
	for i, line := range strings.Split(tr.render(), "\n") {
		if got := ansi.StringWidth(line); got != 40 {
			t.Fatalf("line %d width = %d, want 40: %q", i, got, line)
		}
	}
}
