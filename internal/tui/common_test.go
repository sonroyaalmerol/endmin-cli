package tui

import (
	"github.com/charmbracelet/x/ansi"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFillLineReappliesBackground(t *testing.T) {
	st := NewStyles()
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
	st := NewStyles()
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
	st := NewStyles()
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

func TestFormatTokens(t *testing.T) {
	cases := []struct {
		in   int
		want string
	}{
		{0, "0"},
		{7, "7"},
		{999, "999"},
		{1000, "1k"},
		{1200, "1.2k"},
		{1234, "1.2k"},
		{9999, "10k"},
		{12000, "12k"},
		{123456, "123k"},
		{999999, "999k"},
		{1000000, "1M"},
		{1200000, "1.2M"},
		{12345678, "12.3M"},
	}
	for _, tc := range cases {
		if got := FormatTokens(tc.in); got != tc.want {
			t.Fatalf("FormatTokens(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestShortenHome(t *testing.T) {
	cases := []struct {
		path string
		home string
		want string
	}{
		{"/home/u", "/home/u", "~"},
		{"/home/u/code/x", "/home/u", "~/code/x"},
		{"/home/other/x", "/home/u", "/home/other/x"},
		{"relative/dir", "/home/u", "relative/dir"},
		{"/home/u", "", "/home/u"},
	}
	for _, tc := range cases {
		if got := ShortenHome(tc.path, tc.home); got != tc.want {
			t.Fatalf("ShortenHome(%q, %q) = %q, want %q", tc.path, tc.home, got, tc.want)
		}
	}
}

func TestProviderModelLabel(t *testing.T) {
	if got := ProviderModelLabel("deepseek/deepseek-chat"); got != "(deepseek) deepseek-chat" {
		t.Fatalf("label = %q", got)
	}
	if got := ProviderModelLabel("antigravity/gemini-4-neon-medium"); got != "(antigravity) gemini-4-neon-medium" {
		t.Fatalf("label = %q", got)
	}
	if got := ProviderModelLabel(""); got != "no model" {
		t.Fatalf("label = %q", got)
	}
}

func TestFuzzyScoreOrdering(t *testing.T) {
	candidates := []string{"xxab", "xa-b", "abx", "zzz"}
	ranked := RankMatches("ab", candidates, 0)
	want := []string{"abx", "xa-b", "xxab"}
	if !slices.Equal(ranked, want) {
		t.Fatalf("rankMatches = %v, want %v", ranked, want)
	}
	if len(RankMatches("ab", candidates, 2)) != 2 {
		t.Fatal("expected the limit to cap the matches")
	}
}

func TestRankMatchesFilters(t *testing.T) {
	ranked := RankMatches("mod", []string{"/model", "/hotkeys", "/thinking"}, 8)
	if !slices.Equal(ranked, []string{"/model"}) {
		t.Fatalf("rankMatches = %v, want [/model]", ranked)
	}
}

func TestMarkdownRendersAndCaches(t *testing.T) {
	md := NewMarkdown(NewStyles())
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

func TestFrameSequenceAndCadence(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	first := SpinnerFrame(base)
	for i := 0; i < len(SpinnerFrames)*2; i++ {
		got := SpinnerFrame(base.Add(time.Duration(i) * frameDelay))
		want := SpinnerFrames[i%len(SpinnerFrames)]
		if got != want {
			t.Fatalf("frame %d = %q, want %q", i, got, want)
		}
	}
	if SpinnerFrame(base.Add(frameDelay/2)) != first {
		t.Fatal("the frame changed before the cadence elapsed")
	}
}

func TestSpinnerAdvance(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	var spinner Spinner
	spinner.Advance(base)
	if got, want := spinner.Render(), SpinnerFrame(base); got != want {
		t.Fatalf("render = %q, want %q", got, want)
	}
	if len(SpinnerFrames) != 10 {
		t.Fatalf("frames = %d, want 10", len(SpinnerFrames))
	}
}
