package webui

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const (
	diffContext = "ctx"
	diffAdd     = "add"
	diffDel     = "del"

	diffCellCap = 4000
)

type diffLine = views.DiffLine

func diffLines(oldText *string, newText string) []diffLine {
	if oldText == nil {
		return addedLines(newText)
	}
	oldLines := splitLines(*oldText)
	newLines := splitLines(newText)
	if len(oldLines) > diffCellCap || len(newLines) > diffCellCap {
		return appendedLines(oldLines, newLines)
	}
	return lcsDiff(oldLines, newLines)
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	trimmed := strings.TrimSuffix(text, "\n")
	if trimmed == "" {
		return []string{""}
	}
	return strings.Split(trimmed, "\n")
}

func addedLines(text string) []diffLine {
	lines := splitLines(text)
	out := make([]diffLine, 0, len(lines))
	for i, line := range lines {
		out = append(out, diffLine{Op: diffAdd, New: i + 1, Text: line})
	}
	return out
}

func appendedLines(oldLines, newLines []string) []diffLine {
	out := make([]diffLine, 0, len(oldLines)+len(newLines))
	for i, line := range oldLines {
		out = append(out, diffLine{Op: diffDel, Old: i + 1, Text: line})
	}
	for i, line := range newLines {
		out = append(out, diffLine{Op: diffAdd, New: i + 1, Text: line})
	}
	return out
}

func lcsDiff(oldLines, newLines []string) []diffLine {
	n, m := len(oldLines), len(newLines)
	table := make([][]int, n+1)
	for i := range table {
		table[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				table[i][j] = table[i+1][j+1] + 1
				continue
			}
			table[i][j] = max(table[i+1][j], table[i][j+1])
		}
	}
	out := make([]diffLine, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case oldLines[i] == newLines[j]:
			out = append(out, diffLine{Op: diffContext, Old: i + 1, New: j + 1, Text: oldLines[i]})
			i++
			j++
		case table[i+1][j] >= table[i][j+1]:
			out = append(out, diffLine{Op: diffDel, Old: i + 1, Text: oldLines[i]})
			i++
		default:
			out = append(out, diffLine{Op: diffAdd, New: j + 1, Text: newLines[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, diffLine{Op: diffDel, Old: i + 1, Text: oldLines[i]})
	}
	for ; j < m; j++ {
		out = append(out, diffLine{Op: diffAdd, New: j + 1, Text: newLines[j]})
	}
	return out
}
