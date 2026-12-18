package view

import (
	"cmp"
	"slices"
	"strings"
)

// Rank is the candidates a query finds, the best first; limit 0 is all of
// them. Every frontend filters a List with it.
func Rank(query string, candidates []string, limit int) []string {
	type scored struct {
		value string
		score int
	}
	matches := make([]scored, 0, len(candidates))
	for _, candidate := range candidates {
		if score, ok := fuzzy(query, candidate); ok {
			matches = append(matches, scored{candidate, score})
		}
	}
	if query != "" {
		slices.SortStableFunc(matches, func(a, b scored) int {
			return cmp.Or(b.score-a.score, strings.Compare(a.value, b.value))
		})
	}
	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]string, len(matches))
	for i, match := range matches {
		out[i] = match.value
	}
	return out
}

// Filter is the options of a List that a query finds, the best first.
func Filter(query string, options []Option) []Option {
	if query == "" {
		return options
	}
	at := make(map[string][]int, len(options))
	words := make([]string, len(options))
	for i, option := range options {
		words[i] = strings.TrimSpace(option.Label + " " + option.Search)
		at[words[i]] = append(at[words[i]], i)
	}
	var out []Option
	for _, found := range Rank(query, words, 0) {
		out = append(out, options[at[found][0]])
		at[found] = at[found][1:]
	}
	return out
}

func fuzzy(query, candidate string) (int, bool) {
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
