package workflow

import (
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

type FastLevel int

const (
	FastNone FastLevel = iota
	FastYellow
	FastRed
)

const (
	FastOutcomeComplete = "complete"
	FastOutcomeBlocked  = "blocked"
	FastOutcomeTripped  = "tripped"

	fastTuneSamples = 10
)

type FastHistoryEntry struct {
	Run         string `json:"run"`
	Outcome     string `json:"outcome"`
	PeakContext int64  `json:"peakContext,omitempty"`
	Window      int64  `json:"window,omitempty"`
	Turns       int    `json:"turns,omitempty"`
	Tokens      int64  `json:"tokens,omitempty"`
	At          string `json:"at,omitempty"`
}

func (l FastLevel) String() string {
	switch l {
	case FastYellow:
		return "yellow"
	case FastRed:
		return "red"
	}
	return "none"
}

func FastThresholds(cfg modelconfig.FastBreaker, window int64) (int64, int64) {
	yellowTokens := int64(cfg.YellowTokens)
	redTokens := int64(cfg.RedTokens)
	if window > 0 {
		yellowTokens = min(yellowTokens, window*50/100)
		redTokens = min(redTokens, window*80/100)
	}
	return yellowTokens, redTokens
}

func FastPressure(st State, cfg modelconfig.FastBreaker, window int64) (FastLevel, string) {
	level, reason := FastNone, ""
	consider := func(candidate FastLevel, text string) {
		if candidate > level {
			level, reason = candidate, text
		}
	}
	yellowTokens, redTokens := FastThresholds(cfg, window)
	if st.FastContext > 0 && redTokens > 0 && st.FastContext >= redTokens {
		consider(FastRed, fmt.Sprintf("context reached %d tokens, the %d-token red limit", st.FastContext, redTokens))
	} else if st.FastContext > 0 && yellowTokens > 0 && st.FastContext >= yellowTokens {
		consider(FastYellow, fmt.Sprintf("context reached %d tokens, the %d-token yellow limit", st.FastContext, yellowTokens))
	}
	if cfg.RedTurns > 0 && st.FastTurns >= cfg.RedTurns {
		consider(FastRed, fmt.Sprintf("%d tool turns, the %d-turn red limit", st.FastTurns, cfg.RedTurns))
	} else if cfg.YellowTurns > 0 && st.FastTurns >= cfg.YellowTurns {
		consider(FastYellow, fmt.Sprintf("%d tool turns, the %d-turn yellow limit", st.FastTurns, cfg.YellowTurns))
	}
	if cfg.SpendBudget > 0 {
		switch {
		case st.FastTokens > 0 && st.FastTokens >= cfg.SpendBudget:
			consider(FastRed, fmt.Sprintf("%d tokens spent, the %d-token budget", st.FastTokens, cfg.SpendBudget))
		case st.FastTokens > 0 && st.FastTokens >= cfg.SpendBudget/2:
			consider(FastYellow, fmt.Sprintf("%d tokens spent, half of the %d-token budget", st.FastTokens, cfg.SpendBudget))
		}
	}
	return level, reason
}

func TuneFastBreaker(base, overrides modelconfig.FastBreaker, history []FastHistoryEntry) (modelconfig.FastBreaker, int) {
	if !base.AutoTune {
		return base, 0
	}
	if base.YellowTokens <= 0 || base.RedTokens <= 0 || base.YellowTurns <= 0 || base.RedTurns <= 0 {
		return base, 0
	}
	completed := 0
	var peaks []int64
	var turns []int
	for _, entry := range history {
		if entry.Outcome != FastOutcomeComplete {
			continue
		}
		completed++
		if entry.PeakContext > 0 {
			peaks = append(peaks, entry.PeakContext)
		}
		if entry.Turns > 0 {
			turns = append(turns, entry.Turns)
		}
	}
	if completed < fastTuneSamples {
		return base, 0
	}
	tuned := base
	if overrides.YellowTokens == 0 && len(peaks) >= fastTuneSamples {
		tuned.YellowTokens = int(fastClampInt64(fastRoundTenths(fastPercentile(peaks, 90)*11), int64(base.YellowTokens)/2, int64(base.YellowTokens)*2))
	}
	if overrides.RedTokens == 0 {
		floor := int64(base.RedTokens) / 2
		tuned.RedTokens = int(fastClampInt64(max(int64(tuned.YellowTokens)*2, floor), floor, int64(base.RedTokens)*2))
	}
	tuned.RedTokens = max(tuned.RedTokens, tuned.YellowTokens)
	if overrides.YellowTurns == 0 && len(turns) >= fastTuneSamples {
		tuned.YellowTurns = fastClampInt(fastCeilTenths(fastPercentile(turns, 90)*11), base.YellowTurns/2, base.YellowTurns*2)
	}
	if overrides.RedTurns == 0 {
		floor := base.RedTurns / 2
		tuned.RedTurns = fastClampInt(max(2*tuned.YellowTurns, floor), floor, base.RedTurns*2)
	}
	tuned.RedTurns = max(tuned.RedTurns, tuned.YellowTurns+1)
	if overrides.SpendBudget == 0 {
		tuned.SpendBudget = int64(tuned.YellowTokens) * int64(tuned.RedTurns)
	}
	return tuned, completed
}

func fastPercentile[T int | int64](values []T, percentile int) T {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := min(max((percentile*len(sorted)+99)/100, 1), len(sorted))
	return sorted[rank-1]
}

func fastRoundTenths(value int64) int64 {
	return (value + 5) / 10
}

func fastCeilTenths(value int) int {
	return (value + 9) / 10
}

func fastClampInt64(value, low, high int64) int64 {
	if high < low {
		high = low
	}
	return max(low, min(value, high))
}

func fastClampInt(value, low, high int) int {
	if high < low {
		high = low
	}
	return max(low, min(value, high))
}
