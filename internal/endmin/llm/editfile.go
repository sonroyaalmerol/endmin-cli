package llm

import (
	"bytes"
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

var EditFileRequiredKeys = []string{"path", "old", "new"}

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
			// A file authored on Windows ends every line with CRLF, while the model
			// quotes the lines it saw with LF. Match and diff against the LF form so
			// a CRLF file needs no special quoting, then restore CRLF on write so the
			// edit does not silently rewrite every line ending in the file.
			crlf := hasCRLF(data)
			content := strings.ReplaceAll(string(data), "\r\n", "\n")
			old := strings.ReplaceAll(parsed.Old, "\r\n", "\n")
			replacement := strings.ReplaceAll(parsed.New, "\r\n", "\n")
			if old == replacement {
				return "", errors.New("the old and new strings are identical")
			}
			offsets := matchOffsets(content, old)
			if parsed.ExpectedCount > 0 && len(offsets) != parsed.ExpectedCount {
				return "", fmt.Errorf("expected %d occurrence(s) of the old string in %s, found %d", parsed.ExpectedCount, parsed.Path, len(offsets))
			}
			if len(offsets) == 0 {
				if lineNo, line, ok := closestLine(content, old); ok {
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
			updated, changes := applyEdits(content, old, replacement, selected)
			diff := formatUnifiedDiff(parsed.Path, content, updated, changes)
			out := updated
			if crlf {
				out = strings.ReplaceAll(updated, "\n", "\r\n")
			}
			if err := os.WriteFile(resolved, []byte(out), info.Mode().Perm()); err != nil {
				return "", err
			}
			return diff + fmt.Sprintf("\nreplaced %d occurrence(s)", len(selected)), nil
		},
	}
}

// hasCRLF reports whether the file uses Windows line endings. A file counts as
// CRLF when its first line break is a CRLF: mixed files are rare, and rewriting
// every break to the first one found is the least surprising repair.
func hasCRLF(data []byte) bool {
	if index := bytes.IndexByte(data, '\n'); index > 0 {
		return data[index-1] == '\r'
	}
	return false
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
	buffer := make([]byte, 0, len(content))
	changes := make([]editChange, 0, len(offsets))
	oldCount := 1 + strings.Count(old[:len(old)-1], "\n")
	newCount := oldCount + strings.Count(replacement, "\n") - strings.Count(old, "\n")
	last := 0
	oldLine := 0
	newLine := 0
	for _, offset := range offsets {
		chunk := content[last:offset]
		buffer = append(buffer, chunk...)
		newlines := strings.Count(chunk, "\n")
		oldLine += newlines
		newLine += newlines
		oldStart := oldLine
		newStart := newLine
		changes = append(changes, editChange{oldStart: oldStart, oldEnd: oldStart + oldCount - 1, newStart: newStart, newEnd: newStart + newCount - 1})
		buffer = append(buffer, replacement...)
		newLine += strings.Count(replacement, "\n")
		oldLine += strings.Count(old, "\n")
		last = offset + len(old)
	}
	buffer = append(buffer, content[last:]...)
	return string(buffer), changes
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
	buffer := make([]byte, 0, 4096)
	buffer = append(buffer, "--- "...)
	buffer = append(buffer, path...)
	buffer = append(buffer, "\n+++ "...)
	buffer = append(buffer, path...)
	buffer = append(buffer, '\n')
	for _, group := range groups {
		first := group[0]
		last := group[len(group)-1]
		contextStart := max(0, first.oldStart-editDiffContext)
		contextEnd := max(min(len(oldLines)-1, last.oldEnd+editDiffContext), contextStart)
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
