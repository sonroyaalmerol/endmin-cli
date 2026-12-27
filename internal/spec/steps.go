package spec

import (
	"regexp"
	"slices"
	"strconv"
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
		if steps, _ := splitAt(lines, start); len(steps) > 0 {
			return steps
		}
	}
	return nil
}

func splitAt(lines []string, start *regexp.Regexp) (steps []string, first int) {
	var current []string
	inFence := false
	flush := func() {
		if text := strings.TrimSpace(strings.Join(current, "\n")); text != "" {
			steps = append(steps, text)
		}
		current = nil
	}
	found := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
		} else if !inFence && start.MatchString(line) {
			flush()
			if !found {
				first = i
			}
			found = true
		}
		if found {
			current = append(current, line)
		}
	}
	flush()
	if !found {
		return nil, 0
	}
	return steps, first
}

var stepOrdinal = regexp.MustCompile(`^(?:###\s+(?:Step\s+)?)?(\d+)(?:[.):\s]|$)`)

func StepBrief(plan, step string) (string, bool) {
	lines := strings.Split(plan, "\n")
	headings := headingLines(lines)
	isSteps := func(i int) bool {
		heading, _ := headingText(strings.TrimSpace(lines[i]))
		return heading == normalizeHeading(StepsHeading)
	}
	at := slices.IndexFunc(headings, isSteps)
	if at < 0 || slices.ContainsFunc(headings[at+1:], isSteps) {
		return "", false
	}
	start, end := headings[at]+1, len(lines)
	if at+1 < len(headings) {
		end = headings[at+1]
	}
	preamble, ok := stepsPreamble(lines[start:end])
	if !ok || !slices.Contains(Steps(plan), step) {
		return "", false
	}
	brief := slices.Concat(lines[:start], preamble, []string{step, ""}, lines[end:])
	return strings.TrimSpace(strings.Join(brief, "\n")), true
}

func headingLines(lines []string) []int {
	var headings []int
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		} else if _, ok := headingText(trimmed); ok && !inFence {
			headings = append(headings, i)
		}
	}
	return headings
}

func stepsPreamble(body []string) ([]string, bool) {
	for _, start := range []*regexp.Regexp{stepHeading, numberedItem} {
		steps, first := splitAt(body, start)
		if len(steps) == 0 {
			continue
		}
		for i, step := range steps {
			match := stepOrdinal.FindStringSubmatch(step)
			if match == nil || match[1] != strconv.Itoa(i+1) {
				return nil, false
			}
		}
		if start == numberedItem && slices.ContainsFunc(body[first:], endsList) {
			return nil, false
		}
		return body[:first], true
	}
	return nil, false
}

func endsList(line string) bool {
	return strings.TrimLeft(line, " \t") == line && strings.TrimSpace(line) != "" && !numberedItem.MatchString(line)
}

const StepsHeading = "Steps"
