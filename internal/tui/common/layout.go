package common

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type Layout struct {
	Width   int
	Height  int
	Compact bool
	Short   bool
}

func NewLayout(width, height int) Layout {
	w := WidthOr(width)
	if w < styles.MinWidth {
		w = styles.MinWidth
	}
	if height < 0 {
		height = 0
	}
	return Layout{Width: w, Height: height, Compact: w < styles.CompactWidth, Short: height < styles.ShortHeight}
}

func (l Layout) Content() int {
	return ContentWidth(l.Width)
}

func WidthOr(width int) int {
	if width <= 0 {
		return styles.DefaultWidth
	}
	return width
}

func ContentWidth(width int) int {
	return max(1, WidthOr(width)-2*styles.Gutter)
}

func InnerWidth(total int, st lipgloss.Style) int {
	return max(1, total-st.GetHorizontalFrameSize())
}

func Fit(line string, width int) string {
	if width < 0 {
		width = 0
	}
	return ansi.Truncate(line, width, styles.Ellipsis)
}

func FitBlock(block string, width int) string {
	if block == "" {
		return ""
	}
	lines := strings.Split(block, "\n")
	for i := range lines {
		lines[i] = Fit(lines[i], width)
	}
	return strings.Join(lines, "\n")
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
	pad := strings.Repeat(" ", n)
	lines := strings.Split(block, "\n")
	for i, line := range lines {
		if line == "" {
			continue
		}
		lines[i] = pad + line
	}
	return strings.Join(lines, "\n")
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
	if ansi.StringWidth(left)+styles.ColumnGap+rightWidth > width {
		if rightWidth >= width-styles.ColumnGap {
			return Fit(right, width)
		}
		left = Fit(left, max(width-rightWidth-styles.ColumnGap, 0))
	}
	if left == "" {
		return right
	}
	padding := width - ansi.StringWidth(left) - rightWidth
	if padding < styles.ColumnGap {
		padding = styles.ColumnGap
	}
	return left + strings.Repeat(" ", padding) + right
}
