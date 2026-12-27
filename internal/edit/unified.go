package edit

import (
	"fmt"
	"strings"
)

const (
	maxUnifiedBytes = 16 << 10
	unifiedContext  = 3
)

type unifiedChange struct {
	oldStart int
	oldEnd   int
	newStart int
	newEnd   int
}

func mergeChanges(changes []unifiedChange) []unifiedChange {
	merged := make([]unifiedChange, 0, len(changes))
	for _, change := range changes {
		if len(merged) == 0 {
			merged = append(merged, change)
			continue
		}
		last := &merged[len(merged)-1]
		if change.oldStart <= last.oldEnd+1 {
			last.oldEnd = max(last.oldEnd, change.oldEnd)
			last.newEnd = max(last.newEnd, change.newEnd)
			continue
		}
		merged = append(merged, change)
	}
	return merged
}

func groupChanges(changes []unifiedChange) [][]unifiedChange {
	groups := make([][]unifiedChange, 0, len(changes))
	for _, change := range changes {
		if len(groups) == 0 {
			groups = append(groups, []unifiedChange{change})
			continue
		}
		lastGroup := groups[len(groups)-1]
		last := lastGroup[len(lastGroup)-1]
		if change.oldStart <= last.oldEnd+2*unifiedContext {
			groups[len(groups)-1] = append(lastGroup, change)
			continue
		}
		groups = append(groups, []unifiedChange{change})
	}
	return groups
}

const diffBytesHint = 4 << 10

func Unified(path, before, after string, hunks []Hunk) string {
	oldLines := splitUnifiedLines(before)
	newLines := splitUnifiedLines(after)
	changes := make([]unifiedChange, 0, len(hunks))
	for _, h := range hunks {
		changes = append(changes, unifiedChange{h.From, h.FromEnd - 1, h.To, h.ToEnd - 1})
	}
	groups := groupChanges(mergeChanges(changes))
	buffer := make([]byte, 0, diffBytesHint)
	buffer = append(buffer, "--- "...)
	buffer = append(buffer, path...)
	buffer = append(buffer, "\n+++ "...)
	buffer = append(buffer, path...)
	buffer = append(buffer, '\n')
	for _, group := range groups {
		first := group[0]
		last := group[len(group)-1]
		contextStart := max(0, first.oldStart-unifiedContext)
		contextEnd := max(min(len(oldLines)-1, last.oldEnd+unifiedContext), contextStart)
		newContextStart := first.newStart - (first.oldStart - contextStart)
		newContextEnd := last.newEnd + (contextEnd - last.oldEnd)
		newLength := max(0, newContextEnd-newContextStart+1)
		newLine := newContextStart + 1
		if newLength == 0 {
			newLine = newContextStart
		}
		buffer = fmt.Appendf(buffer, "@@ -%d,%d +%d,%d @@\n", contextStart+1, contextEnd-contextStart+1, newLine, newLength)
		position := contextStart
		for _, change := range group {
			for position < change.oldStart && position < len(oldLines) {
				buffer = append(buffer, ' ')
				buffer = append(buffer, oldLines[position]...)
				buffer = append(buffer, '\n')
				position++
			}
			for index := change.oldStart; index <= change.oldEnd && index < len(oldLines); index++ {
				buffer = append(buffer, '-')
				buffer = append(buffer, oldLines[index]...)
				buffer = append(buffer, '\n')
			}
			for index := change.newStart; index <= change.newEnd && index < len(newLines); index++ {
				buffer = append(buffer, '+')
				buffer = append(buffer, newLines[index]...)
				buffer = append(buffer, '\n')
			}
			position = change.oldEnd + 1
		}
		for position <= contextEnd && position < len(oldLines) {
			buffer = append(buffer, ' ')
			buffer = append(buffer, oldLines[position]...)
			buffer = append(buffer, '\n')
			position++
		}
	}
	text := strings.TrimSuffix(string(buffer), "\n")
	if len(text) > maxUnifiedBytes {
		return text[:maxUnifiedBytes] + "\n[diff truncated]"
	}
	return text
}

func splitUnifiedLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
