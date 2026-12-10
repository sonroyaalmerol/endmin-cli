package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	EditFileToolName = "edit_file"

	maxEditDiffBytes = 16 << 10
	editDiffContext  = 3
)

var EditFileArgKeys = []string{"path", "old", "new", "replaceAll", "expectedCount"}

type editFileArgs struct {
	Path          string `json:"path"`
	Old           string `json:"old"`
	New           string `json:"new"`
	ReplaceAll    bool   `json:"replaceAll,omitempty"`
	ExpectedCount int    `json:"expectedCount,omitempty"`
}

type editChange struct {
	oldStart int
	oldEnd   int
	newStart int
	newEnd   int
}

func editFileTool(w workspace) Tool {
	return Tool{
		Name:        EditFileToolName,
		Description: "Replace exact text in a workspace file and return a unified diff. Prefer this over sed -i, perl -pi and rewriting whole files. Set replaceAll to replace every occurrence; expectedCount asserts how many occurrences must exist.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path","old","new"],"properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"replaceAll":{"type":"boolean"},"expectedCount":{"type":"integer","minimum":1}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed editFileArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if parsed.Old == "" {
				return "", errors.New("the old string is empty")
			}
			if parsed.Old == parsed.New {
				return "", errors.New("the old and new strings are identical")
			}
			if _, _, ok := w.mountKey(parsed.Path); ok {
				return "", fmt.Errorf("%w: %s", ErrMountReadOnly, parsed.Path)
			}
			resolved, err := w.resolve(parsed.Path, true)
			if err != nil {
				return "", err
			}
			data, err := os.ReadFile(resolved)
			if err != nil {
				return "", err
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return "", err
			}
			content := string(data)
			offsets := matchOffsets(content, parsed.Old)
			if parsed.ExpectedCount > 0 && len(offsets) != parsed.ExpectedCount {
				return "", fmt.Errorf("expected %d occurrence(s) of the old string in %s, found %d", parsed.ExpectedCount, parsed.Path, len(offsets))
			}
			if len(offsets) == 0 {
				if lineNo, line, ok := closestLine(content, parsed.Old); ok {
					return "", fmt.Errorf("the old string does not occur in %s\nclosest line %d: %s", parsed.Path, lineNo, line)
				}
				return "", fmt.Errorf("the old string does not occur in %s", parsed.Path)
			}
			if len(offsets) > 1 && !parsed.ReplaceAll {
				numbers := make([]string, 0, min(len(offsets), 10))
				for _, offset := range offsets[:min(len(offsets), 10)] {
					numbers = append(numbers, fmt.Sprintf("%d", strings.Count(content[:offset], "\n")+1))
				}
				return "", fmt.Errorf("the old string occurs %d times in %s at lines %s; add context or set replaceAll", len(offsets), parsed.Path, strings.Join(numbers, ", "))
			}
			selected := offsets
			if !parsed.ReplaceAll {
				selected = offsets[:1]
			}
			updated, changes := applyEdits(content, parsed.Old, parsed.New, selected)
			diff := formatUnifiedDiff(parsed.Path, content, updated, changes)
			if err := os.WriteFile(resolved, []byte(updated), info.Mode().Perm()); err != nil {
				return "", err
			}
			return diff + fmt.Sprintf("\nreplaced %d occurrence(s)", len(selected)), nil
		},
	}
}

func matchOffsets(content, old string) []int {
	if old == "" {
		return nil
	}
	offsets := make([]int, 0, 4)
	start := 0
	for {
		index := strings.Index(content[start:], old)
		if index < 0 {
			break
		}
		position := start + index
		offsets = append(offsets, position)
		start = position + len(old)
	}
	return offsets
}

func closestLine(content, old string) (int, string, bool) {
	oldLines := strings.Split(old, "\n")
	needle := strings.Join(strings.Fields(oldLines[0]), "")
	if needle == "" {
		return 0, "", false
	}
	for index, line := range strings.Split(content, "\n") {
		stripped := strings.Join(strings.Fields(line), "")
		if strings.Contains(stripped, needle) {
			return index + 1, strings.TrimSpace(line), true
		}
	}
	return 0, "", false
}

func applyEdits(content, old, replacement string, offsets []int) (string, []editChange) {
	var builder strings.Builder
	builder.Grow(len(content))
	changes := make([]editChange, 0, len(offsets))
	last := 0
	delta := 0
	for _, offset := range offsets {
		builder.WriteString(content[last:offset])
		newOffset := offset + delta
		builder.WriteString(replacement)
		oldStart := lineIndex(content, offset)
		oldEnd := lineIndex(content, offset+len(old)-1)
		newStart := lineIndexAt(builder.String(), newOffset)
		newEnd := newStart
		if replacement != "" {
			newEnd = lineIndexAt(builder.String(), newOffset+len(replacement)-1)
		}
		changes = append(changes, editChange{oldStart: oldStart, oldEnd: oldEnd, newStart: newStart, newEnd: newEnd})
		last = offset + len(old)
		delta += len(replacement) - len(old)
	}
	builder.WriteString(content[last:])
	return builder.String(), changes
}

func lineIndex(text string, offset int) int {
	if offset <= 0 {
		return 0
	}
	if offset > len(text) {
		offset = len(text)
	}
	return strings.Count(text[:offset], "\n")
}

func lineIndexAt(text string, offset int) int {
	return lineIndex(text, offset)
}

func mergeChanges(changes []editChange) []editChange {
	merged := make([]editChange, 0, len(changes))
	for _, change := range changes {
		if len(merged) == 0 {
			merged = append(merged, change)
			continue
		}
		last := &merged[len(merged)-1]
		if change.oldStart <= last.oldEnd+1 {
			if change.oldEnd > last.oldEnd {
				last.oldEnd = change.oldEnd
			}
			if change.newEnd > last.newEnd {
				last.newEnd = change.newEnd
			}
			continue
		}
		merged = append(merged, change)
	}
	return merged
}

func groupChanges(changes []editChange) [][]editChange {
	groups := make([][]editChange, 0, len(changes))
	for _, change := range changes {
		if len(groups) == 0 {
			groups = append(groups, []editChange{change})
			continue
		}
		lastGroup := groups[len(groups)-1]
		last := lastGroup[len(lastGroup)-1]
		if change.oldStart <= last.oldEnd+2*editDiffContext {
			groups[len(groups)-1] = append(lastGroup, change)
			continue
		}
		groups = append(groups, []editChange{change})
	}
	return groups
}

func formatUnifiedDiff(path, original, updated string, changes []editChange) string {
	oldLines := splitDiffLines(original)
	newLines := splitDiffLines(updated)
	merged := mergeChanges(changes)
	groups := groupChanges(merged)
	var builder strings.Builder
	builder.WriteString("--- " + path + "\n")
	builder.WriteString("+++ " + path + "\n")
	for _, group := range groups {
		first := group[0]
		last := group[len(group)-1]
		contextStart := max(0, first.oldStart-editDiffContext)
		contextEnd := min(len(oldLines)-1, last.oldEnd+editDiffContext)
		if contextEnd < contextStart {
			contextEnd = contextStart
		}
		newContextStart := first.newStart - (first.oldStart - contextStart)
		newContextEnd := last.newEnd + (contextEnd - last.oldEnd)
		fmt.Fprintf(&builder, "@@ -%d,%d +%d,%d @@\n", contextStart+1, contextEnd-contextStart+1, newContextStart+1, newContextEnd-newContextStart+1)
		position := contextStart
		for _, change := range group {
			for position < change.oldStart && position < len(oldLines) {
				builder.WriteString(" " + oldLines[position] + "\n")
				position++
			}
			for index := change.oldStart; index <= change.oldEnd && index < len(oldLines); index++ {
				builder.WriteString("-" + oldLines[index] + "\n")
			}
			for index := change.newStart; index <= change.newEnd && index < len(newLines); index++ {
				builder.WriteString("+" + newLines[index] + "\n")
			}
			position = change.oldEnd + 1
		}
		for position <= contextEnd && position < len(oldLines) {
			builder.WriteString(" " + oldLines[position] + "\n")
			position++
		}
	}
	text := strings.TrimSuffix(builder.String(), "\n")
	if len(text) > maxEditDiffBytes {
		return text[:maxEditDiffBytes] + "\n[diff truncated]"
	}
	return text
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
