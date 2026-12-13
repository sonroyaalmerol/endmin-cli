package common

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type Common struct {
	Styles *styles.Styles
	Cwd    string
	Home   string
}

func WrapRows(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	lines := make([]string, 0, 16)
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, strings.Split(ansi.Wrap(line, width, ""), "\n")...)
	}
	return lines
}

func VisualRows(text string, width int) int {
	if width < 1 {
		width = 1
	}
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		cells := ansi.StringWidth(line)
		lineRows := (cells + width - 1) / width
		if lineRows < 1 {
			lineRows = 1
		}
		rows += lineRows
	}
	return rows
}

func Truncate(text string, width int) string {
	return ansi.Truncate(text, width, "")
}

func BgCodes(bg lipgloss.Style) (string, string) {
	background := bg.GetBackground()
	if background == nil {
		return "", ""
	}
	rendered := lipgloss.NewStyle().Background(background).Render(" ")
	idx := strings.Index(rendered, " ")
	if idx < 0 {
		return "", ""
	}
	return rendered[:idx], rendered[idx+1:]
}

func FillLine(line string, bg lipgloss.Style, width int) string {
	if width <= 0 {
		return line
	}
	line = ansi.Truncate(line, width, "")
	prefix, suffix := BgCodes(bg)
	if prefix == "" {
		return line + strings.Repeat(" ", max(width-ansi.StringWidth(line), 0))
	}
	line = strings.ReplaceAll(line, "\x1b[0m", "\x1b[0m"+prefix)
	line = strings.ReplaceAll(line, "\x1b[m", "\x1b[m"+prefix)
	padding := width - ansi.StringWidth(line)
	if padding < 0 {
		line = ansi.Truncate(line, width, "")
		padding = width - ansi.StringWidth(line)
	}
	return prefix + line + strings.Repeat(" ", max(padding, 0)) + suffix
}

func FillBlock(text string, bg lipgloss.Style, width int) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = FillLine(lines[i], bg, width)
	}
	return strings.Join(lines, "\n")
}
