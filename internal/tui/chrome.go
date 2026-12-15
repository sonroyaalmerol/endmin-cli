package tui

import (
	"strings"
)

type DialogChrome struct {
	Title     string
	Help      string
	WrapTitle bool
}

func DialogFrame(st *Styles, width int, c DialogChrome, body func(inner int) string) string {
	total := min(WidthOr(width), DialogMaxWidth)
	inner := InnerWidth(total, st.Dialog.View)
	lines := make([]string, 0, 4)
	for _, line := range strings.Split(c.Title, "\n") {
		if line == "" {
			continue
		}
		if c.WrapTitle {
			for _, row := range WrapRows(line, inner) {
				lines = append(lines, st.Dialog.Title.Bold(true).Render(row))
			}
			continue
		}
		lines = append(lines, Fit(st.Dialog.Title.Bold(true).Render(line), inner))
	}
	if text := body(inner); text != "" {
		lines = append(lines, text)
	}
	if help := collapseHints(inner, c.Help); help != "" {
		lines = append(lines, Fit(st.Dialog.Dim.Render(help), inner))
	}
	out := st.Dialog.View.Render(strings.Join(lines, "\n"))
	return FitBlock(out, width)
}

func collapseHints(width int, text string) string {
	if text == "" {
		return ""
	}
	return Hints(width, " · ", strings.Split(text, " · ")...)
}
