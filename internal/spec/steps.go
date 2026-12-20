package spec

import (
	"regexp"
	"strings"
)

// Section is the body under a level-two heading of markdown.
func Section(markdown, heading string) (string, bool) {
	body, ok := parseSections(markdown)[normalizeHeading(heading)]
	return body, ok
}

var (
	stepHeading  = regexp.MustCompile(`^###\s+\S`)
	numberedItem = regexp.MustCompile(`^\d+[.)]\s+\S`)
	bulletItem   = regexp.MustCompile(`^[-*+]\s+\S`)
)

// Steps splits a plan's Steps section into its steps: at its level-three
// headings, else at its top-level numbered items, else at its top-level
// bullets. A plan whose steps none of these mark has none.
func Steps(plan string) []string {
	body, ok := Section(plan, StepsHeading)
	if !ok {
		return nil
	}
	lines := strings.Split(body, "\n")
	for _, start := range []*regexp.Regexp{stepHeading, numberedItem, bulletItem} {
		if steps := splitAt(lines, start); len(steps) > 0 {
			return steps
		}
	}
	return nil
}

func splitAt(lines []string, start *regexp.Regexp) []string {
	var steps []string
	var current []string
	inFence := false
	flush := func() {
		if text := strings.TrimSpace(strings.Join(current, "\n")); text != "" {
			steps = append(steps, text)
		}
		current = nil
	}
	found := false
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
		} else if !inFence && start.MatchString(line) {
			flush()
			found = true
		}
		if found {
			current = append(current, line)
		}
	}
	flush()
	if !found {
		return nil
	}
	return steps
}

// StepsHeading is the plan section that lists its steps.
const StepsHeading = "Steps"
