package workflow

import (
	"fmt"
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

func fastTunedBase() modelconfig.FastBreaker {
	base := (modelconfig.Config{}).FastBreakerConfig()
	base.AutoTune = true
	return base
}

func fastCompleteHistory(peaks []int64, turns []int) []FastHistoryEntry {
	entries := make([]FastHistoryEntry, 0, len(peaks))
	for i := range peaks {
		entries = append(entries, FastHistoryEntry{Run: fmt.Sprintf("run-%02d", i), Outcome: FastOutcomeComplete, PeakContext: peaks[i], Turns: turns[i]})
	}
	return entries
}

func fastFlatHistory(count int, peak int64, turns int) []FastHistoryEntry {
	peaks := make([]int64, count)
	turnsOut := make([]int, count)
	for i := range peaks {
		peaks[i] = peak
		turnsOut[i] = turns
	}
	return fastCompleteHistory(peaks, turnsOut)
}

func TestTuneFastBreakerNeedsSamplesAndAutoTune(t *testing.T) {
	base := fastTunedBase()
	base.AutoTune = false
	if got, samples := TuneFastBreaker(base, modelconfig.FastBreaker{}, fastFlatHistory(20, 40000, 20)); got != base || samples != 0 {
		t.Fatalf("auto-tune off = %+v (%d samples), want the base config", got, samples)
	}
	base.AutoTune = true
	if got, samples := TuneFastBreaker(base, modelconfig.FastBreaker{}, fastFlatHistory(fastTuneSamples-1, 40000, 20)); got != base || samples != 0 {
		t.Fatalf("nine samples = %+v (%d samples), want the base config", got, samples)
	}
	entries := append(fastFlatHistory(fastTuneSamples-1, 40000, 20), FastHistoryEntry{Outcome: FastOutcomeTripped, PeakContext: 90000, Turns: 40})
	if got, samples := TuneFastBreaker(base, modelconfig.FastBreaker{}, entries); got != base || samples != 0 {
		t.Fatalf("trips must not count as samples: %+v (%d samples)", got, samples)
	}
}

func TestTuneFastBreakerDerivesThresholds(t *testing.T) {
	base := fastTunedBase()
	cases := []struct {
		name   string
		peak   int64
		turns  int
		yellow int
		red    int
		yturns int
		rturns int
	}{
		{"p90 in range", 40000, 20, 44000, 88000, 22, 44},
		{"clamped high", 1000000, 1000, 64000, 128000, 24, 48},
		{"clamped low", 100, 1, 16000, 32000, 6, 12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, samples := TuneFastBreaker(base, modelconfig.FastBreaker{}, fastFlatHistory(10, tc.peak, tc.turns))
			if samples != 10 {
				t.Fatalf("samples = %d, want 10", samples)
			}
			if got.YellowTokens != tc.yellow || got.RedTokens != tc.red || got.YellowTurns != tc.yturns || got.RedTurns != tc.rturns {
				t.Fatalf("tuned = %+v, want yellow %d red %d turns %d/%d", got, tc.yellow, tc.red, tc.yturns, tc.rturns)
			}
			if got.SpendBudget != int64(got.YellowTokens)*int64(got.RedTurns) {
				t.Fatalf("spend budget = %d, want the derived value", got.SpendBudget)
			}
			if got.RedTokens < got.YellowTokens || got.RedTurns <= got.YellowTurns {
				t.Fatalf("tuned limits violate red > yellow: %+v", got)
			}
		})
	}
}

func TestTuneFastBreakerPercentileUsesSortedPeaks(t *testing.T) {
	base := fastTunedBase()
	peaks := []int64{10000, 20000, 30000, 40000, 40000, 40000, 40000, 40000, 40000, 200000}
	turns := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 20}
	got, _ := TuneFastBreaker(base, modelconfig.FastBreaker{}, fastCompleteHistory(peaks, turns))
	if got.YellowTokens != 44000 {
		t.Fatalf("yellow tokens = %d, want the p90 peak (40000) with margin", got.YellowTokens)
	}
	if got.YellowTurns != 10 {
		t.Fatalf("yellow turns = %d, want the p90 turn count (9) with margin", got.YellowTurns)
	}
}

func TestTuneFastBreakerKeepsExplicitValues(t *testing.T) {
	cfg := modelconfig.Config{FastBreaker: &modelconfig.FastBreaker{
		AutoTune:     true,
		YellowTokens: 20000,
		RedTurns:     30,
	}}
	base := cfg.FastBreakerConfig()
	got, samples := TuneFastBreaker(base, cfg.FastBreakerOverrides(), fastFlatHistory(10, 40000, 20))
	if samples != 10 {
		t.Fatalf("samples = %d, want 10", samples)
	}
	if got.YellowTokens != 20000 || got.RedTurns != 30 {
		t.Fatalf("tuned = %+v, want the explicit 20000 tokens and 30 red turns", got)
	}
	if got.RedTokens != 40000 {
		t.Fatalf("red tokens = %d, want the default 40000 derived from the explicit yellow", got.RedTokens)
	}
	if got.YellowTurns != 22 {
		t.Fatalf("yellow turns = %d, want the tuned 22", got.YellowTurns)
	}
}

func TestTuneFastBreakerNeverInvertsRed(t *testing.T) {
	cfg := modelconfig.Config{FastBreaker: &modelconfig.FastBreaker{
		AutoTune:     true,
		YellowTokens: 32000,
		RedTokens:    32000,
		YellowTurns:  10,
		RedTurns:     10,
	}}
	base := cfg.FastBreakerConfig()
	got, _ := TuneFastBreaker(base, modelconfig.FastBreaker{}, fastFlatHistory(10, 100, 1))
	if got.YellowTurns != 5 || got.RedTurns != 10 {
		t.Fatalf("tuned turns = %d/%d, want 5/10 with red above yellow", got.YellowTurns, got.RedTurns)
	}
	if got.YellowTokens != 16000 || got.RedTokens != 32000 {
		t.Fatalf("tuned tokens = %d/%d, want 16000/32000", got.YellowTokens, got.RedTokens)
	}
	if got.RedTurns <= got.YellowTurns || got.RedTokens < got.YellowTokens {
		t.Fatalf("tuned limits = %+v, want red above yellow", got)
	}
}

func TestTuneFastBreakerIgnoresUnknownOutcomesAndZeroPeaks(t *testing.T) {
	base := fastTunedBase()
	entries := fastFlatHistory(10, 0, 0)
	entries = append(entries, fastCompleteHistory([]int64{900000}, []int{100})...)
	got, samples := TuneFastBreaker(base, modelconfig.FastBreaker{}, entries)
	if samples != 11 {
		t.Fatalf("samples = %d, want 11", samples)
	}
	if got.YellowTokens != 32000 || got.YellowTurns != 12 {
		t.Fatalf("zero peaks and turns must keep the base tokens and turns: %+v", got)
	}
}
