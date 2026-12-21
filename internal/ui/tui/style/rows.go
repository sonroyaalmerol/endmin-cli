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

const (
	AnimTickDelay = 33 * time.Millisecond
	// SpinTickDelay is enough while nothing but a spinner moves.
	SpinTickDelay = scanDelay
)

type AnimTickMsg struct{}

var SpinnerFrames = []string{"·", "◇", "◈", "◆", "◈", "◇"}

const frameDelay = 110 * time.Millisecond

func SpinnerFrame(now time.Time) string {
	return SpinnerFrames[step(now, frameDelay, len(SpinnerFrames))]
}

func step(now time.Time, every time.Duration, n int) int {
	if now.IsZero() {
		now = time.Now()
	}
	idx := int(now.UnixMilli()/every.Milliseconds()) % n
	if idx < 0 {
		idx += n
	}
	return idx
}

const (
	scanCells = 5
	scanDelay = 90 * time.Millisecond
)

// ScanFrame is a visor whose glint sweeps from end to end and back.
func ScanFrame(now time.Time, st Styles) string {
	at := step(now, scanDelay, 2*scanCells-2)
	if at >= scanCells {
		at = 2*scanCells - 2 - at
	}
	out := ""
	for n := range scanCells {
		switch d := at - n; {
		case d == 0:
			out += st.Rule.Glint.Render("━")
		case d == 1 || d == -1:
			out += st.Rule.Accent.Render("━")
		default:
			out += st.Rule.Dim.Render("━")
		}
	}
	return out
}

const (
	shimmerDelay = 45 * time.Millisecond
	shimmerSpan  = 12
)

// Shimmer is text in accent with a glint that runs across it.
func Shimmer(text string, now time.Time, st Styles) string {
	runes := []rune(text)
	at := step(now, shimmerDelay, len(runes)+2*shimmerSpan) - shimmerSpan
	out := ""
	from := 0
	flush := func(to int, style lipgloss.Style) {
		if to > from {
			out += style.Render(string(runes[from:to]))
			from = to
		}
	}
	for n := range runes {
		d := n - at
		if d < -2 || d > 2 {
			continue
		}
		flush(n, st.Rule.Accent)
		style := st.Rule.Sheen
		if d == 0 {
			style = st.Rule.Glint
		}
		out += style.Render(string(runes[n]))
		from = n + 1
	}
	flush(len(runes), st.Rule.Accent)
	return out
}
