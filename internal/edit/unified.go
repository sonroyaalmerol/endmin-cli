package edit

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	maxUnifiedBytes = 16 << 10
	unifiedContext  = 3
	diffBytesHint   = 4 << 10
	noNewline       = "\n\\ No newline at end of file\n"
)

// Unified is the change to one file as a patch, cut to a readable size.
func Unified(path, before, after string) string {
	text := Patch(path, path, before, after, unifiedContext)
	if len(text) > maxUnifiedBytes {
		return text[:maxUnifiedBytes] + "\n[diff truncated]"
	}
	return text
}

// Patch is the unified diff of two texts, empty when they are the same.
func Patch(from, to, before, after string, context int) string {
	a, b := wholeLines(before), wholeLines(after)
	hunks := Diff(a, b)
	if len(hunks) == 0 {
		return ""
	}
	out := fmt.Appendf(make([]byte, 0, diffBytesHint), "--- %s\n+++ %s\n", from, to)
	for i := 0; i < len(hunks); {
		next := i + 1
		for next < len(hunks) && hunks[next].From-hunks[next-1].FromEnd <= 2*context {
			next++
		}
		first, last := hunks[i], hunks[next-1]
		lead := min(first.From, context)
		tail := min(len(a)-last.FromEnd, context)
		at := first.From - lead
		out = fmt.Appendf(out, "@@ -%s +%s @@\n", span(at, last.FromEnd+tail), span(first.To-lead, last.ToEnd+tail))
		for _, h := range hunks[i:next] {
			out = appendLines(out, ' ', a[at:h.From])
			out = appendLines(out, '-', a[h.From:h.FromEnd])
			out = appendLines(out, '+', b[h.To:h.ToEnd])
			at = h.FromEnd
		}
		out = appendLines(out, ' ', a[at:at+tail])
		i = next
	}
	return strings.TrimSuffix(string(out), "\n")
}

func wholeLines(text string) []string {
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func span(start, end int) string {
	switch end - start {
	case 0:
		return strconv.Itoa(start) + ",0"
	case 1:
		return strconv.Itoa(start + 1)
	}
	return strconv.Itoa(start+1) + "," + strconv.Itoa(end-start)
}

func appendLines(out []byte, kind byte, lines []string) []byte {
	for _, line := range lines {
		out = append(append(out, kind), line...)
		if !strings.HasSuffix(line, "\n") {
			out = append(out, noNewline...)
		}
	}
	return out
}
