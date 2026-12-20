package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"

	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
)

// scrollThumb is where the scrollbar's thumb starts and how many rows it
// takes, for a view of viewH rows out of total, scrolled to top.
func scrollThumb(top, viewH, total int) (start, size int) {
	size = stylepkg.Clamp(viewH*viewH/total, 1, viewH)
	start = stylepkg.Clamp(top*(viewH-size)/max(total-viewH, 1), 0, viewH-size)
	return start, size
}

// withScrollbar puts the scrollbar in the last column of the rows in view,
// so the short rows in view are padded to reach it. lines are left as they
// are: they can be the transcript's own rows.
func (a *ui) withScrollbar(lines []string, top int) []string {
	if a.total <= a.viewH || a.viewH <= 0 || a.width <= 1 {
		return lines
	}
	start, size := scrollThumb(top, a.viewH, a.total)
	out := make([]string, a.viewH)
	width := a.width - 1
	for i := range out {
		row := ""
		if i < len(lines) {
			row = lines[i]
		}
		w := ansi.StringWidth(row)
		if w > width {
			row = ansi.Truncate(row, width, "")
			w = ansi.StringWidth(row)
		}
		row += strings.Repeat(" ", width-w)
		if i >= start && i < start+size {
			row += a.st.Rule.Accent.Render("┃")
		} else {
			row += a.st.Rule.Dim.Render("│")
		}
		out[i] = row
	}
	return out
}
