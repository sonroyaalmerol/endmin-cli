package tui

import "github.com/sonroyaalmerol/endmin-cli/internal/tui/common"

func rankMatches(query string, candidates []string, limit int) []string {
	return common.RankMatches(query, candidates, limit)
}
