package dialog

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type Chrome struct {
	Title     string
	Help      string
	WrapTitle bool
}

func Frame(st *styles.Styles, width int, c Chrome, body func(inner int) string) string {
	total := min(common.WidthOr(width), styles.DialogMaxWidth)
	inner := common.InnerWidth(total, st.Dialog.View)
	lines := make([]string, 0, 4)
	for _, line := range strings.Split(c.Title, "\n") {
		if line == "" {
			continue
		}
		if c.WrapTitle {
			for _, row := range common.WrapRows(line, inner) {
				lines = append(lines, st.Dialog.Title.Bold(true).Render(row))
			}
			continue
		}
		lines = append(lines, common.Fit(st.Dialog.Title.Bold(true).Render(line), inner))
	}
	if text := body(inner); text != "" {
		lines = append(lines, text)
	}
	if help := collapseHints(inner, c.Help); help != "" {
		lines = append(lines, common.Fit(st.Dialog.Dim.Render(help), inner))
	}
	out := st.Dialog.View.Render(strings.Join(lines, "\n"))
	return common.FitBlock(out, width)
}

func collapseHints(width int, text string) string {
	if text == "" {
		return ""
	}
	return common.Hints(width, " · ", strings.Split(text, " · ")...)
}
