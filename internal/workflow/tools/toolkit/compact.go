package toolkit

import (
	"fmt"
	"strings"
)

const (
	// DefaultMaxLines is how many lines of command output a tool returns
	// unless the call asks for another limit.
	DefaultMaxLines = 120
	// MaxLinesCeiling bounds what a call may ask for.
	MaxLinesCeiling = 1000
	// maxLineRunes cuts a single very long line, such as minified JSON.
	maxLineRunes = 400
)

// Compact shortens command output for a model while keeping what it needs:
// runs of identical lines collapse to one with a count, overlong lines are
// cut, and when more than maxLines remain the first quarter and the last
// three quarters are kept with a marker saying how many lines were left out,
// because errors usually sit at the end.
func Compact(text string, maxLines int) string {
	if maxLines <= 0 {
		maxLines = DefaultMaxLines
	}
	maxLines = min(maxLines, MaxLinesCeiling)
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return ""
	}
	lines := collapseRepeats(strings.Split(text, "\n"))
	for i, line := range lines {
		if runes := []rune(line); len(runes) > maxLineRunes {
			lines[i] = string(runes[:maxLineRunes]) + fmt.Sprintf(" … (%d more characters)", len(runes)-maxLineRunes)
		}
	}
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	head := max(maxLines/4, 1)
	tail := maxLines - head
	omitted := len(lines) - head - tail
	kept := append(append(lines[:head:head], fmt.Sprintf("… %d lines omitted …", omitted)), lines[len(lines)-tail:]...)
	return strings.Join(kept, "\n")
}

func collapseRepeats(lines []string) []string {
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		j := i + 1
		for j < len(lines) && lines[j] == lines[i] {
			j++
		}
		if run := j - i; run > 2 {
			out = append(out, lines[i], fmt.Sprintf("… previous line repeated %d more times", run-1))
		} else {
			out = append(out, lines[i:j]...)
		}
		i = j
	}
	return out
}
