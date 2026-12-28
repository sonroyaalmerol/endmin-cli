package memory

import (
	"slices"
	"strings"
	"unicode"
)

const (
	wordWeight   = 1
	stageWeight  = 2
	symbolWeight = 3
	pathWeight   = 4

	subjectWord     = 4
	minSharedWords  = 3
	maxRelatedRules = 5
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

// SameSubject are the rules that share enough words with a rule to be about the
// same thing, so that one may say the opposite of another.
func SameSubject(rule Rule, among []Rule) []Rule {
	words := subjectWords(rule)
	var out []Rule
	for _, other := range among {
		if other.Name == rule.Name {
			continue
		}
		theirs, shared := subjectWords(other), 0
		for word := range theirs {
			if words[word] {
				shared++
			}
		}
		if shared >= minSharedWords && shared*3 >= min(len(words), len(theirs)) {
			out = append(out, other)
		}
	}
	return out[:min(len(out), maxRelatedRules)]
}

func subjectWords(rule Rule) map[string]bool {
	words := map[string]bool{}
	for word := range strings.FieldsFuncSeq(strings.ToLower(rule.Name+" "+rule.Content), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(word) >= subjectWord {
			words[word] = true
		}
	}
	return words
}
