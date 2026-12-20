package spec

import (
	"regexp"
	"strings"
)

func Section(markdown, heading string) (string, bool) {
	body, ok := parseSections(markdown)[normalizeHeading(heading)]
	return body, ok
}

var (
	stepHeading  = regexp.MustCompile(`^###\s+\S`)
	numberedItem = regexp.MustCompile(`^\d+[.)]\s+\S`)
	bulletItem   = regexp.MustCompile(`^[-*+]\s+\S`)
)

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

const StepsHeading = "Steps"
