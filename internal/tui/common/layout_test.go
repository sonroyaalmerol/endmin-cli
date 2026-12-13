package common

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

func TestNewLayoutBreakpoints(t *testing.T) {
	cases := []struct {
		name    string
		width   int
		height  int
		want    int
		compact bool
		short   bool
	}{
		{name: "wide and tall", width: 120, height: 40, want: 120, compact: false, short: false},
		{name: "just below compact", width: 59, height: 40, want: 59, compact: true, short: false},
		{name: "compact edge", width: 60, height: 40, want: 60, compact: false, short: false},
		{name: "just below short", width: 120, height: 23, want: 120, compact: false, short: true},
		{name: "short edge", width: 120, height: 24, want: 120, compact: false, short: false},
		{name: "zero clamps", width: 0, height: 0, want: styles.DefaultWidth, compact: false, short: true},
		{name: "tiny clamps", width: 5, height: 10, want: styles.MinWidth, compact: true, short: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lay := NewLayout(tc.width, tc.height)
			if lay.Width != tc.want {
				t.Fatalf("width = %d, want %d", lay.Width, tc.want)
			}
			if lay.Compact != tc.compact {
				t.Fatalf("compact = %v, want %v", lay.Compact, tc.compact)
			}
			if lay.Short != tc.short {
				t.Fatalf("short = %v, want %v", lay.Short, tc.short)
			}
			if lay.Height != max(tc.height, 0) {
				t.Fatalf("height = %d, want %d", lay.Height, tc.height)
			}
		})
	}
}

func TestContentWidth(t *testing.T) {
	cases := []struct {
		width int
		want  int
	}{
		{width: 0, want: styles.DefaultWidth - 2*styles.Gutter},
		{width: 1, want: 1},
		{width: 2, want: 1},
		{width: 40, want: 40 - 2*styles.Gutter},
	}
	for _, tc := range cases {
		if got := ContentWidth(tc.width); got != tc.want {
			t.Fatalf("ContentWidth(%d) = %d, want %d", tc.width, got, tc.want)
		}
	}
	lay := NewLayout(40, 20)
	if got := lay.Content(); got != ContentWidth(40) {
		t.Fatalf("Layout.Content() = %d, want %d", got, ContentWidth(40))
	}
}

func TestInnerWidth(t *testing.T) {
	st := lipgloss.NewStyle().Padding(0, 1)
	if got := InnerWidth(40, st); got != 38 {
		t.Fatalf("InnerWidth = %d, want 38", got)
	}
	if got := InnerWidth(1, st); got != 1 {
		t.Fatalf("InnerWidth floor = %d, want 1", got)
	}
	if got := InnerWidth(20, lipgloss.NewStyle()); got != 20 {
		t.Fatalf("InnerWidth without frame = %d, want 20", got)
	}
}

func TestFit(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		width int
		want  string
	}{
		{name: "short", line: "abc", width: 10, want: "abc"},
		{name: "clips with tail", line: "abcdef", width: 4, want: "abc" + styles.Ellipsis},
		{name: "ansi", line: "\x1b[31mabcdef\x1b[0m", width: 3, want: "\x1b[31mab" + styles.Ellipsis + "\x1b[0m"},
		{name: "zero", line: "abc", width: 0, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Fit(tc.line, tc.width)
			if got != tc.want {
				t.Fatalf("Fit(%q, %d) = %q, want %q", tc.line, tc.width, got, tc.want)
			}
			if ansi.StringWidth(got) > tc.width {
				t.Fatalf("Fit(%q, %d) is %d columns", tc.line, tc.width, ansi.StringWidth(got))
			}
		})
	}
	if got := Clip("abcdef", 3); got != "abc" {
		t.Fatalf("Clip = %q, want %q", got, "abc")
	}
	block := FitBlock("abcdef\n\x1b[32mghijkl\x1b[0m", 4)
	for _, line := range strings.Split(block, "\n") {
		if ansi.StringWidth(line) > 4 {
			t.Fatalf("FitBlock line %q is too wide", line)
		}
	}
}

func TestIndent(t *testing.T) {
	got := Indent("one\n\ntwo", 2)
	if got != "  one\n\n  two" {
		t.Fatalf("Indent = %q", got)
	}
	if got := Indent("", 2); got != "" {
		t.Fatalf("Indent empty = %q", got)
	}
}

func TestHangAlignsContinuations(t *testing.T) {
	got := Hang("✓ ", "one two three four", 10)
	lines := strings.Split(got, "\n")
	if len(lines) < 2 {
		t.Fatalf("expected wrapped output, got %q", got)
	}
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, "  ") {
			t.Fatalf("continuation %q does not start with the prefix width", line)
		}
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > 10 {
			t.Fatalf("line %q is wider than 10", line)
		}
	}
}

func TestFirstFit(t *testing.T) {
	if got := FirstFit(40, "short", "a much longer candidate"); got != "short" {
		t.Fatalf("FirstFit = %q, want short", got)
	}
	long := "a much longer candidate"
	got := FirstFit(5, "too wide here", long)
	if ansi.StringWidth(got) > 5 {
		t.Fatalf("FirstFit fallback %q is too wide", got)
	}
	if got := FirstFit(5); got != "" {
		t.Fatalf("FirstFit with no candidates = %q", got)
	}
}

func TestHintsDropTrailing(t *testing.T) {
	hints := []string{"esc interrupt", "ctrl+c clear/exit", "/ commands", "@ files"}
	got := Hints(40, " · ", hints...)
	if got != "esc interrupt · ctrl+c clear/exit" {
		t.Fatalf("Hints = %q", got)
	}
	if got := Hints(200, " · ", hints...); got != strings.Join(hints, " · ") {
		t.Fatalf("Hints wide = %q", got)
	}
	got = Hints(3, " · ", hints...)
	if ansi.StringWidth(got) > 3 {
		t.Fatalf("Hints first hint %q is too wide", got)
	}
}

func TestColumns(t *testing.T) {
	cases := []struct {
		name  string
		left  string
		right string
		width int
	}{
		{name: "wide", left: "left side", right: "right side", width: 120},
		{name: "narrow", left: "left side", right: "right side", width: 30},
		{name: "tiny", left: "left side", right: "right side", width: 10},
		{name: "right only", left: "", right: "right side", width: 30},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Columns(tc.left, tc.right, tc.width)
			if ansi.StringWidth(got) > tc.width {
				t.Fatalf("Columns(%q, %q, %d) = %q which is %d columns", tc.left, tc.right, tc.width, got, ansi.StringWidth(got))
			}
			if !strings.HasSuffix(got, tc.right) {
				t.Fatalf("Columns(%q, %q, %d) = %q lost the right column", tc.left, tc.right, tc.width, got)
			}
		})
	}
	got := Columns("left", "right", 20)
	if got != "left"+"           "+"right" {
		t.Fatalf("Columns pads to the width: %q", got)
	}
}
