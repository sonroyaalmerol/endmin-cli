package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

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
