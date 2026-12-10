package workflow

import (
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

type FastLevel int

const (
	FastNone FastLevel = iota
	FastYellow
	FastRed
)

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
