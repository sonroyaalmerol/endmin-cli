package tui

func rankMatches(query string, candidates []string, limit int) []string {
	return RankMatches(query, candidates, limit)
}
