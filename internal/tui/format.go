package tui

import (
	"fmt"
	"strconv"
	"strings"
)

func formatTokens(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	switch {
	case n < 10000:
		return trimZero(fmt.Sprintf("%.1fk", float64(n)/1000))
	case n < 1000000:
		return fmt.Sprintf("%dk", n/1000)
	default:
		return trimZero(fmt.Sprintf("%.1fM", float64(n)/1000000))
	}
}

func trimZero(s string) string {
	return strings.Replace(s, ".0", "", 1)
}

func shortenHome(path, home string) string {
	if home == "" {
		return path
	}
	home = strings.TrimSuffix(home, "/")
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+"/") {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}

func fuzzyScore(query, candidate string) (int, bool) {
	if query == "" {
		return 0, true
	}
	q := strings.ToLower(query)
	c := strings.ToLower(candidate)
	score := 0
	qi := 0
	prev := -2
	for ci := 0; ci < len(c) && qi < len(q); ci++ {
		if c[ci] != q[qi] {
			continue
		}
		add := 1
		switch {
		case ci == 0:
			add += 20
		case isBoundary(c[ci-1]):
			add += 12
		case ci == prev+1:
			add += 6
		}
		if prev >= 0 && ci > prev+1 {
			add -= 2 * (ci - prev - 1)
		}
		score += add
		prev = ci
		qi++
	}
	if qi < len(q) {
		return 0, false
	}
	if strings.HasPrefix(c, q) {
		score += 30
	}
	score -= len(c) / 4
	return score, true
}

func isBoundary(b byte) bool {
	switch b {
	case '-', '_', '.', '/', ' ', '@', ':':
		return true
	}
	return false
}

func rankMatches(query string, candidates []string, limit int) []string {
	type scored struct {
		value string
		score int
	}
	matches := make([]scored, 0, len(candidates))
	for _, candidate := range candidates {
		score, ok := fuzzyScore(query, candidate)
		if !ok {
			continue
		}
		matches = append(matches, scored{value: candidate, score: score})
	}
	for i := 1; i < len(matches); i++ {
		for j := i; j > 0; j-- {
			if matches[j].score > matches[j-1].score ||
				(matches[j].score == matches[j-1].score && matches[j].value < matches[j-1].value) {
				matches[j], matches[j-1] = matches[j-1], matches[j]
				continue
			}
			break
		}
	}
	out := make([]string, 0, len(matches))
	for i, match := range matches {
		if limit > 0 && i >= limit {
			break
		}
		out = append(out, match.value)
	}
	return out
}
