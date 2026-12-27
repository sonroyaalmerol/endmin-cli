package memory

import (
	"slices"
	"strings"
)

const (
	wordWeight   = 1
	stageWeight  = 2
	symbolWeight = 3
	pathWeight   = 4
)

type Need struct {
	Task    string
	Stage   string
	Symbols []string
	Paths   []string
}

func (n Need) Score(text string, globs []string, p Provenance) int {
	text = strings.ToLower(text + " " + strings.Join(p.Applicability, " "))
	score := 0
	for _, word := range strings.Fields(strings.ToLower(n.Task)) {
		if strings.Contains(text, word) {
			score += wordWeight
		}
	}
	for _, symbol := range n.Symbols {
		if symbol != "" && strings.Contains(text, strings.ToLower(symbol)) {
			score += symbolWeight
		}
	}
	if slices.ContainsFunc(p.Applicability, func(a string) bool { return strings.EqualFold(a, n.Stage) }) {
		score += stageWeight
	}
	patterns := slices.Concat(globs, p.Applicability, p.Sources)
	for _, path := range n.Paths {
		if slices.ContainsFunc(patterns, func(pattern string) bool { return MatchGlob(pattern, path) }) {
			score += pathWeight
		}
	}
	return score
}
