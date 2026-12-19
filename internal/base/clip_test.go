package base_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

func TestHead(t *testing.T) {
	mixed := "aé€😀"
	tests := []struct {
		name string
		text string
		max  int
		want string
	}{
		{name: "ascii cut", text: "hello", max: 3, want: "hel"},
		{name: "ascii unchanged", text: "hello", max: 5, want: "hello"},
		{name: "max past length", text: "hello", max: 10, want: "hello"},
		{name: "zero", text: "hello", max: 0, want: ""},
		{name: "negative", text: "hello", max: -1, want: ""},
		{name: "inside two-byte rune", text: mixed, max: 2, want: "a"},
		{name: "inside three-byte rune", text: mixed, max: 5, want: "aé"},
		{name: "inside four-byte rune", text: mixed, max: 8, want: "aé€"},
		{name: "at rune end", text: mixed, max: 10, want: mixed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := base.Head(tt.text, tt.max); got != tt.want {
				t.Fatalf("Head(%q, %d) = %q, want %q, so the cut keeps all of the text up to the limit and never splits a rune", tt.text, tt.max, got, tt.want)
			}
		})
	}
}

func TestClipBytes(t *testing.T) {
	mixed := "aé€😀"
	tests := []struct {
		name string
		text string
		max  int
		want string
	}{
		{name: "zero", text: "hello", max: 0, want: "…"},
		{name: "one", text: "hello", max: 1, want: "h…"},
		{name: "equal length", text: "hello", max: 5, want: "hello"},
		{name: "multibyte cut", text: mixed, max: 2, want: "a…"},
		{name: "multibyte rune end", text: mixed, max: 3, want: "aé…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := base.ClipBytes(tt.text, tt.max); got != tt.want {
				t.Fatalf("ClipBytes(%q, %d) = %q, want %q, so the cut keeps whole runes and appends an ellipsis only when it cuts", tt.text, tt.max, got, tt.want)
			}
		})
	}
}

func TestClipRunes(t *testing.T) {
	mixed := "aé€😀"
	tests := []struct {
		name string
		text string
		max  int
		want string
	}{
		{name: "zero", text: "hello", max: 0, want: ""},
		{name: "one", text: "hello", max: 1, want: "…"},
		{name: "equal length", text: "hello", max: 5, want: "hello"},
		{name: "multibyte cut", text: mixed, max: 3, want: "aé…"},
		{name: "multibyte equal length", text: mixed, max: 4, want: mixed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := base.ClipRunes(tt.text, tt.max); got != tt.want {
				t.Fatalf("ClipRunes(%q, %d) = %q, want %q, so the cut counts runes and appends an ellipsis only when it cuts", tt.text, tt.max, got, tt.want)
			}
		})
	}
}

func TestFirstLine(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "single line", text: "one line", want: "one line"},
		{name: "empty", text: "", want: ""},
		{name: "multi-line", text: "first\nsecond\nthird", want: "first"},
		{name: "trailing newline", text: "first\n", want: "first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := base.FirstLine(tt.text); got != tt.want {
				t.Fatalf("FirstLine(%q) = %q, want %q, the text before the first newline", tt.text, got, tt.want)
			}
		})
	}
}

func TestOneLine(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "single line", text: "one line", want: "one line"},
		{name: "empty", text: "", want: ""},
		{name: "newlines and tabs", text: "first\n\tsecond\r\nthird", want: "first second third"},
		{name: "space runs and edges", text: "  first   second  ", want: "first second"},
		{name: "unicode spaces", text: "first\u00a0second", want: "first second"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := base.OneLine(tt.text); got != tt.want {
				t.Fatalf("OneLine(%q) = %q, want %q, so all white space collapses to single spaces", tt.text, got, tt.want)
			}
		})
	}
}

func TestPlural(t *testing.T) {
	tests := []struct {
		n    int
		want string
	}{
		{n: 0, want: "s"},
		{n: 1, want: ""},
		{n: 2, want: "s"},
	}
	for _, tt := range tests {
		if got := base.Plural(tt.n); got != tt.want {
			t.Fatalf("Plural(%d) = %q, want %q, since only one takes no suffix", tt.n, got, tt.want)
		}
	}
}
