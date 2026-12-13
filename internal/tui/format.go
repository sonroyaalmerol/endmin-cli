package tui

import "github.com/sonroyaalmerol/endmin-cli/internal/tui/common"

func fuzzyScore(query, candidate string) (int, bool) {
	return common.FuzzyScore(query, candidate)
}

func rankMatches(query string, candidates []string, limit int) []string {
	return common.RankMatches(query, candidates, limit)
}
