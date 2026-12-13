package tui

import (
	"strings"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/ansi"
)

type markdown struct {
	styles styles
	cache  map[int]*glamour.TermRenderer
}

func newMarkdown(st styles) *markdown {
	return &markdown{styles: st, cache: map[int]*glamour.TermRenderer{}}
}

func (m *markdown) render(text string, width int) string {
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
		built, err := glamour.NewTermRenderer(glamour.WithStyles(m.styles.markdownConfig()), glamour.WithWordWrap(width))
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

func (s styles) markdownConfig() ansi.StyleConfig {
	boolPtr := func(v bool) *bool { return &v }
	colorPtr := func(hex string) *string {
		return &hex
	}
	block := func(color string, bold bool) ansi.StyleBlock {
		return ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Color: colorPtr(color), Bold: boolPtr(bold)}}
	}
	config := ansi.StyleConfig{
		Document: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{Color: colorPtr(hexText)},
		},
		Heading: block(hexMDHeading, true),
		H1:      block(hexMDHeading, true),
		H2:      block(hexMDHeading, true),
		H3:      block(hexMDHeading, true),
		H4:      block(hexMDHeading, true),
		H5:      block(hexMDHeading, true),
		H6:      block(hexMDHeading, true),
		Text:    ansi.StylePrimitive{Color: colorPtr(hexText)},
		Strong:  ansi.StylePrimitive{Bold: boolPtr(true)},
		Emph:    ansi.StylePrimitive{Italic: boolPtr(true)},
		Strikethrough: ansi.StylePrimitive{
			CrossedOut: boolPtr(true),
		},
		HorizontalRule: ansi.StylePrimitive{Color: colorPtr(hexMDHr)},
		Item:           ansi.StylePrimitive{BlockPrefix: "• "},
		Enumeration:    ansi.StylePrimitive{BlockPrefix: ". "},
		Task: ansi.StyleTask{
			Ticked:   "[✓] ",
			Unticked: "[ ] ",
		},
		Link:     ansi.StylePrimitive{Color: colorPtr(hexMDLink), Underline: boolPtr(true)},
		LinkText: ansi.StylePrimitive{Color: colorPtr(hexMDLink)},
		Code: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color:  colorPtr(hexMDCode),
				Prefix: " ",
				Suffix: " ",
			},
		},
		CodeBlock: ansi.StyleCodeBlock{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{Color: colorPtr(hexMDCodeBlock)},
				Margin:         uintPtr(2),
			},
			Chroma: chromaStyle(hexMDCodeBlock),
		},
		BlockQuote: ansi.StyleBlock{
			Indent:      uintPtr(1),
			IndentToken: strPtr("│ "),
			StylePrimitive: ansi.StylePrimitive{
				Color: colorPtr(hexMDQuote),
			},
		},
		List: ansi.StyleList{
			LevelIndent: 2,
		},
	}
	return config
}

func chromaStyle(hex string) *ansi.Chroma {
	return &ansi.Chroma{
		Text:        ansi.StylePrimitive{Color: strPtr(hex)},
		Name:        ansi.StylePrimitive{Color: strPtr(hex)},
		Literal:     ansi.StylePrimitive{Color: strPtr(hex)},
		Comment:     ansi.StylePrimitive{Color: strPtr(hexDim)},
		Keyword:     ansi.StylePrimitive{Color: strPtr(hexAccent)},
		Operator:    ansi.StylePrimitive{Color: strPtr(hexText)},
		Punctuation: ansi.StylePrimitive{Color: strPtr(hexMuted)},
	}
}

func uintPtr(v uint) *uint {
	return &v
}

func strPtr(v string) *string {
	return &v
}
