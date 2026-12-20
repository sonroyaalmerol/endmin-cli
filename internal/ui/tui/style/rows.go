package style

import (
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const QuietFrame = "◌"

const WaitingFrame = "?"

func WrapRows(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	lines := make([]string, 0, strings.Count(text, "\n")+1)
	for rest := text; ; {
		line, more, found := strings.Cut(rest, "\n")
		if line == "" || ansi.StringWidth(line) <= width {
			lines = append(lines, line)
		} else {
			lines = append(lines, strings.Split(ansi.Wrap(line, width, ""), "\n")...)
		}
		if !found {
			return lines
		}
		rest = more
	}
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

func BgCodes(bg lipgloss.Style) (string, string) {
	background := bg.GetBackground()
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
	line = Clip(line, width)
	prefix, suffix := BgCodes(bg)
	if prefix == "" {
		return line + strings.Repeat(" ", max(width-ansi.StringWidth(line), 0))
	}
	line = strings.ReplaceAll(line, "\x1b[0m", "\x1b[0m"+prefix)
	line = strings.ReplaceAll(line, "\x1b[m", "\x1b[m"+prefix)
	padding := width - ansi.StringWidth(line)
	if padding < 0 {
		line = Clip(line, width)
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

const AnimTickDelay = 33 * time.Millisecond

type AnimTickMsg struct{}

var SpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const frameDelay = 80 * time.Millisecond

func SpinnerFrame(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	idx := int(now.UnixMilli()/frameDelay.Milliseconds()) % len(SpinnerFrames)
	if idx < 0 {
		idx += len(SpinnerFrames)
	}
	return SpinnerFrames[idx]
}
