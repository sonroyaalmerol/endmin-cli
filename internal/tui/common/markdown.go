package common

import (
	"strings"

	"charm.land/glamour/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type Markdown struct {
	styles styles.Styles
	cache  map[int]*glamour.TermRenderer
}

func NewMarkdown(st styles.Styles) *Markdown {
	return &Markdown{styles: st, cache: map[int]*glamour.TermRenderer{}}
}

func (m *Markdown) Render(text string, width int) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	if width <= 0 {
		width = 80
	}
	if width < 8 {
		return strings.TrimRight(text, "\n")
	}
	renderer := m.cache[width]
	if renderer == nil {
		built, err := glamour.NewTermRenderer(glamour.WithStyles(m.styles.MarkdownConfig()), glamour.WithWordWrap(width))
		if err != nil {
			return strings.TrimRight(text, "\n")
		}
		renderer = built
		m.cache[width] = renderer
	}
	out, err := renderer.Render(text)
	if err != nil {
		return strings.TrimRight(text, "\n")
	}
	return strings.TrimRight(out, "\n")
}
