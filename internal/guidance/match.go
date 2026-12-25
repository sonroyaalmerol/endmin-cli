package guidance

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

var matchesPrompt = prompt.New("guidance/matches", "Potential matches for this task: {{.Names}}. Check their descriptions and load the ones that fit before acting. Skip any already loaded.", "Names")

// Matches draws attention to a few candidates without loading skill bodies.
// The catalog remains available when the task uses different terminology.
func (g *Guide) Matches(task string, hinted map[string]bool) prompt.Text {
	return matches(task, g.visible(false), hinted)
}

func matches(task string, visible []Skill, hinted map[string]bool) prompt.Text {
	if len(visible) == 0 || task == "" || strings.Contains(task, "<skill_content ") {
		return prompt.Text{}
	}
	words := make(map[string]bool)
	task = strings.ToLower(task[:min(len(task), 4096)])
	for _, word := range skillWords(task) {
		words[word] = true
	}
	type match struct {
		name  string
		score int
	}
	var found []match
	// Keep hyphenated skill names intact for explicit requests.
	for _, word := range strings.FieldsFunc(task, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
	}) {
		words[word] = true
	}
	for _, s := range visible {
		name := strings.ToLower(s.Name)
		if hinted[s.Name] || len(name) > 80 || strings.ContainsAny(name, "\r\n<>") {
			continue
		}
		if words[name] {
			found = append(found, match{s.Name, maxDescRunes + 1})
			continue
		}
		// Repeated words in a long description are only one signal.
		var hits []string
		for _, word := range skillWords(s.Name + " " + s.Description) {
			switch word {
			case "this", "that", "with", "from", "your", "when", "then", "only", "into", "what", "should", "using", "before", "after", "have", "will", "about", "their", "these", "which", "other", "they", "some", "there", "work", "task", "skill":
				continue
			}
			if len(word) >= 4 && words[word] && !slices.Contains(hits, word) {
				hits = append(hits, word)
			}
		}
		if len(hits) >= 2 {
			found = append(found, match{s.Name, len(hits)})
		}
	}
	if len(found) == 0 {
		return prompt.Text{}
	}
	slices.SortStableFunc(found, func(a, b match) int { return cmp.Compare(b.score, a.score) })
	var names []string
	for _, m := range found[:min(len(found), 3)] {
		names = append(names, m.name)
		if hinted != nil {
			hinted[m.name] = true
		}
	}
	return matchesPrompt.With(map[string]any{"Names": strings.Join(names, ", ")})
}

func skillWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}
