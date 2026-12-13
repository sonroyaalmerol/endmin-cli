package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func bgCodes(bg lipgloss.Style) (string, string) {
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

func fillLine(line string, bg lipgloss.Style, width int) string {
	if width <= 0 {
		return line
	}
	line = ansi.Truncate(line, width, "")
	prefix, suffix := bgCodes(bg)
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

func fillBlock(text string, bg lipgloss.Style, width int) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = fillLine(lines[i], bg, width)
	}
	return strings.Join(lines, "\n")
}
