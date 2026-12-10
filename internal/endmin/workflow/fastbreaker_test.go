package workflow

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

func TestFastPressureSignals(t *testing.T) {
	limits := modelconfig.FastBreaker{YellowTokens: 32000, RedTokens: 64000, YellowTurns: 12, RedTurns: 24, SpendBudget: 1000}
	cases := []struct {
		name   string
		st     State
		window int64
		level  FastLevel
		reason string
	}{
		{"none", State{FastTokens: 100, FastTurns: 1, FastContext: 1000}, 0, FastNone, ""},
		{"context yellow", State{FastContext: 32000}, 0, FastYellow, "context reached 32000 tokens, the 32000-token yellow limit"},
		{"context red", State{FastContext: 64000}, 0, FastRed, "context reached 64000 tokens, the 64000-token red limit"},
		{"turns yellow", State{FastTurns: 12}, 0, FastYellow, "12 tool turns, the 12-turn yellow limit"},
		{"turns red", State{FastTurns: 24}, 0, FastRed, "24 tool turns, the 24-turn red limit"},
		{"spend yellow", State{FastTokens: 500}, 0, FastYellow, "500 tokens spent, half of the 1000-token budget"},
		{"spend red", State{FastTokens: 1000}, 0, FastRed, "1000 tokens spent, the 1000-token budget"},
		{"window yellow", State{FastContext: 16000}, 32000, FastYellow, "context reached 16000 tokens, the 16000-token yellow limit"},
		{"window red", State{FastContext: 25600}, 32000, FastRed, "context reached 25600 tokens, the 25600-token red limit"},
		{"widest window wins", State{FastContext: 25600}, 100000, FastNone, ""},
		{"highest signal wins", State{FastContext: 32000, FastTurns: 24}, 0, FastRed, "24 tool turns, the 24-turn red limit"},
	}
	for _, tc := range cases {
		level, reason := FastPressure(tc.st, limits, tc.window)
		if level != tc.level || reason != tc.reason {
			t.Errorf("%s: FastPressure = %v %q, want %v %q", tc.name, level, reason, tc.level, tc.reason)
		}
	}
}

func TestFastPressureIgnoresDisabledSignals(t *testing.T) {
	level, reason := FastPressure(State{FastContext: 1, FastTurns: 1, FastTokens: 1}, modelconfig.FastBreaker{}, 0)
	if level != FastNone || reason != "" {
		t.Fatalf("zero limits = %v %q, want none", level, reason)
	}
	if got := FastRed.String(); got != "red" {
		t.Fatalf("FastRed.String() = %q", got)
	}
	if got := FastYellow.String(); !strings.Contains(got, "yellow") {
		t.Fatalf("FastYellow.String() = %q", got)
	}
}
