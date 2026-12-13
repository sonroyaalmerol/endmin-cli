package dialog

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type Chrome struct {
	Title string
	Help  string
}

func Frame(st *styles.Styles, width int, c Chrome, body func(inner int) string) string {
	total := min(common.WidthOr(width), styles.DialogMaxWidth)
	inner := common.InnerWidth(total, st.Dialog.View)
	lines := make([]string, 0, 4)
	for _, line := range strings.Split(c.Title, "\n") {
		if line == "" {
			continue
		}
		lines = append(lines, common.Fit(st.Dialog.Title.Bold(true).Render(line), inner))
	}
	if text := body(inner); text != "" {
		lines = append(lines, text)
	}
	if c.Help != "" {
		lines = append(lines, common.Fit(st.Dialog.Dim.Render(c.Help), inner))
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
