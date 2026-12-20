package chat

import (
	"testing"
)

func TestSettledHoldsHalfAMarker(t *testing.T) {
	for source, want := range map[string]string{
		"text\n``":        "text\n",
		"text\n-":         "text\n",
		"-":               "",
		"1.":              "",
		"a **bo":          "a **bo**",
		"a **":            "a",
		"a **b*":          "a **b**",
		"use `co":         "use `co`",
		"use `":           "use ",
		"`a**b` done":     "`a**b` done",
		"in 2026":         "in 2026",
		"```go\nx := 1\n": "```go\nx := 1\n",
		"a **b** c":       "a **b** c",
	} {
		if got := settled(source); got != want {
			t.Errorf("settled(%q) = %q, want %q", source, got, want)
		}
	}
}
