package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
)

type Layout struct {
	Width   int
	Height  int
	Compact bool
	Short   bool
}

func NewLayout(width, height int) Layout {
	w := WidthOr(width)
	if w < MinWidth {
		w = MinWidth
	}
	if height < 0 {
		height = 0
	}
	return Layout{Width: w, Height: height, Compact: w < CompactWidth, Short: height < ShortHeight}
}

func (l Layout) Content() int {
	return ContentWidth(l.Width)
}

func WidthOr(width int) int {
	if width <= 0 {
		return DefaultWidth
	}
	return width
}

func ContentWidth(width int) int {
	return max(1, WidthOr(width)-2*Gutter)
}

func InnerWidth(total int, st lipgloss.Style) int {
	return max(1, total-st.GetHorizontalFrameSize())
}

// Fit cuts line to width cells with an ellipsis; a line that fits comes
// back as it is.
func Fit(line string, width int) string {
	if width < 0 {
		width = 0
	}
	if ansi.StringWidth(line) <= width {
		return line
	}
	return ansi.Truncate(line, width, Ellipsis)
}

// FitBlock fits every line of block to width. A block whose lines all fit,
// the usual case, comes back as it is.
func FitBlock(block string, width int) string {
	if block == "" {
		return ""
	}
	var out []byte
	start := 0
	for rest := block; ; {
		line, more, found := strings.Cut(rest, "\n")
		if ansi.StringWidth(line) > max(width, 0) {
			if out == nil {
				out = make([]byte, 0, len(block))
			}
			offset := len(block) - len(rest)
			out = append(out, block[start:offset]...)
			out = append(out, Fit(line, width)...)
			start = offset + len(line)
		}
		if !found {
			break
		}
		rest = more
	}
	if out == nil {
		return block
	}
	return borrow.Own(append(out, block[start:]...))
}

func Clip(line string, width int) string {
	if width < 0 {
		width = 0
	}
	return ansi.Truncate(line, width, "")
}

func Indent(block string, n int) string {
	if n <= 0 || block == "" {
		return block
	}
	// One allocation: every line that is not empty gets n spaces.
	lines := strings.Count(block, "\n") + 1
	out := make([]byte, 0, len(block)+lines*n)
	for rest := block; ; {
		line, more, found := strings.Cut(rest, "\n")
		if line != "" {
			for range n {
				out = append(out, ' ')
			}
			out = append(out, line...)
		}
		if !found {
			return borrow.Own(out)
		}
		out = append(out, '\n')
		rest = more
	}
}

func Hang(prefix, text string, width int) string {
	width = WidthOr(width)
	pad := ansi.StringWidth(prefix)
	if pad == 0 {
		return FitBlock(text, width)
	}
	rows := WrapRows(text, max(width-pad, 1))
	hang := strings.Repeat(" ", pad)
	out := make([]string, 0, len(rows))
	for i, row := range rows {
		switch {
		case i == 0:
			out = append(out, prefix+row)
		case row == "":
			out = append(out, "")
		default:
			out = append(out, hang+row)
		}
	}
	return strings.Join(out, "\n")
}

func FirstFit(width int, candidates ...string) string {
	for _, candidate := range candidates {
		if ansi.StringWidth(candidate) <= width {
			return candidate
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	return Fit(candidates[len(candidates)-1], width)
}

func Hints(width int, sep string, hints ...string) string {
	out := ""
	for _, hint := range hints {
		if hint == "" {
			continue
		}
		next := hint
		if out != "" {
			next = out + sep + hint
		}
		if ansi.StringWidth(next) > width {
			if out == "" {
				return Fit(hint, width)
			}
			return out
		}
		out = next
	}
	return out
}

func Columns(left, right string, width int) string {
	width = WidthOr(width)
	if right == "" {
		return Fit(left, width)
	}
	rightWidth := ansi.StringWidth(right)
	if ansi.StringWidth(left)+ColumnGap+rightWidth > width {
		if rightWidth >= width-ColumnGap {
			return Fit(right, width)
		}
		left = Fit(left, max(width-rightWidth-ColumnGap, 0))
	}
	if left == "" {
		return right
	}
	padding := width - ansi.StringWidth(left) - rightWidth
	if padding < ColumnGap {
		padding = ColumnGap
	}
	return left + strings.Repeat(" ", padding) + right
}

func clamp(value, low, high int) int {
	if high < low {
		return low
	}
	return min(max(value, low), high)
}

// lastRows is the last height rows of a screen that is too tall for its
// terminal, which would cut off the end: the input, or a question's answers.
func lastRows(screen string, height int) string {
	if height <= 0 {
		return screen
	}
	at := len(screen)
	for range height {
		at = strings.LastIndexByte(screen[:at], '\n')
		if at < 0 {
			return screen
		}
	}
	return screen[at+1:]
}

func rowsOf(parts []string, width int) int {
	rows := 0
	for _, part := range parts {
		if part == "" {
			continue
		}
		rows += VisualRows(part, width)
	}
	return rows
}
