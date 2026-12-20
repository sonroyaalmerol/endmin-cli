package chat

import (
	"slices"
	"strings"

	"charm.land/glamour/v2"
	"github.com/charmbracelet/x/ansi"

	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
)

const minMarkdownWidth = 8

type Markdown struct {
	styles stylepkg.Styles
	cache  map[int]*glamour.TermRenderer
	gaps   [blockKinds][blockKinds]uint8
}

func NewMarkdown(st stylepkg.Styles) *Markdown {
	return &Markdown{styles: st, cache: map[int]*glamour.TermRenderer{}}
}

func (m *Markdown) Render(text string, width int) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	width = stylepkg.WidthOr(width)
	if width < minMarkdownWidth {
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
	out, err := renderer.Render(strings.ReplaceAll(text, "\t", strings.Repeat(" ", stylepkg.DiffTabWidth)))
	if err != nil {
		return strings.TrimRight(text, "\n")
	}
	return strings.TrimRight(stylepkg.CompactANSI(out), "\n")
}

type liveMarkdown struct {
	width     int
	end       int
	parts     []livePart
	rows      [][]string
	rowsWidth int
	tallest   int
	shown     int
}

type livePart struct {
	text string
	kind blockKind
	end  int
}

func (i *AssistantItem) LiveRows(width, inner int, finish func(block string) []string) ([]string, bool) {
	text := i.visible()
	if i.final || text == "" {
		return nil, false
	}
	l := &i.live
	inner = max(inner-markerCols, 1)
	l.sync(i.md, text, inner)
	if l.rowsWidth != width || len(l.rows) > len(l.parts) {
		l.rows, l.rowsWidth, l.tallest = nil, width, 0
	}
	if len(text) < l.shown {
		l.tallest = 0
	}
	l.shown = len(text)
	marker := i.common.Styles.Base.Text.Render(AssistantMarker)
	block := func(n int, part livePart) []string {
		if n == 0 {
			return finish(hang(marker, part.text))
		}
		gap := i.md.gap(l.parts[n-1].kind, part.kind)
		return finish(strings.Repeat("\n", gap) + stylepkg.Indent(part.text, markerCols))
	}
	for n := len(l.rows); n < len(l.parts); n++ {
		l.rows = append(l.rows, block(n, l.parts[n]))
	}
	var tail []string
	if last := settled(text[l.end:]); last != "" {
		if rendered := trimBlank(i.md.Render(last, inner)); rendered != "" {
			tail = block(len(l.parts), livePart{text: rendered, kind: kindOf(last)})
		}
	}
	size := len(tail)
	for _, rows := range l.rows {
		size += len(rows)
	}
	l.tallest = max(l.tallest, size)
	out := make([]string, 0, l.tallest)
	for _, rows := range l.rows {
		out = append(out, rows...)
	}
	out = append(out, tail...)
	for len(out) < l.tallest {
		out = append(out, "")
	}
	return out, true
}

func (l *liveMarkdown) sync(md *Markdown, text string, width int) {
	if l.width != width {
		*l = liveMarkdown{width: width}
	}
	for n := len(l.parts); n > 0 && l.parts[n-1].end > len(text); n = len(l.parts) {
		l.parts = l.parts[:n-1]
		l.rows = l.rows[:min(len(l.rows), n-1)]
		l.end = 0
		if n > 1 {
			l.end = l.parts[n-2].end
		}
	}
	for {
		next := nextBlock(text[l.end:])
		if next < 0 {
			return
		}
		source := text[l.end : l.end+next]
		l.end += next
		if part := trimBlank(md.Render(source, width)); part != "" {
			l.parts = append(l.parts, livePart{text: part, kind: kindOf(source), end: l.end})
		}
	}
}

func nextBlock(text string) int {
	fence, content, blank := false, false, false
	for i := 0; i < len(text); {
		end := strings.IndexByte(text[i:], '\n')
		line := text[i:]
		if end >= 0 {
			line = text[i : i+end]
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "" && !fence:
			blank = content
		case blank && line[0] != ' ' && line[0] != '\t':
			return i
		default:
			content, blank = true, false
		}
		if strings.HasPrefix(trimmed, "```") {
			fence = !fence
		}
		if end < 0 {
			return -1
		}
		i += end + 1
	}
	return -1
}

func trimBlank(block string) string {
	for block != "" {
		line, rest, more := strings.Cut(block, "\n")
		if strings.TrimSpace(ansi.Strip(line)) != "" {
			break
		}
		if !more {
			return ""
		}
		block = rest
	}
	for {
		at := strings.LastIndexByte(block, '\n')
		if at < 0 || strings.TrimSpace(ansi.Strip(block[at+1:])) != "" {
			return block
		}
		block = block[:at]
	}
}

type blockKind uint8

const (
	kindParagraph blockKind = iota
	kindHeadingBlock
	kindBullets
	kindNumbers
	kindNested
	kindFence
	kindTable
	kindQuote
	blockKinds
)

func kindOf(source string) blockKind {
	source = strings.TrimLeft(source, "\n")
	line, rest, _ := strings.Cut(source, "\n")
	trimmed := strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(trimmed, "```"):
		return kindFence
	case strings.HasPrefix(trimmed, "#"):
		if strings.TrimSpace(rest) != "" {
			return kindOf(rest)
		}
		return kindHeadingBlock
	case strings.HasPrefix(trimmed, ">"):
		return kindQuote
	case strings.HasPrefix(trimmed, "|"):
		return kindTable
	case strings.HasPrefix(trimmed, "- "), strings.HasPrefix(trimmed, "* "), strings.HasPrefix(trimmed, "+ "):
		if endsNested(rest) {
			return kindNested
		}
		return kindBullets
	}
	digits := 0
	for digits < len(trimmed) && trimmed[digits] >= '0' && trimmed[digits] <= '9' {
		digits++
	}
	if digits > 0 && (strings.HasPrefix(trimmed[digits:], ". ") || strings.HasPrefix(trimmed[digits:], ") ")) {
		if endsNested(rest) {
			return kindNested
		}
		return kindNumbers
	}
	return kindParagraph
}

func endsNested(rest string) bool {
	rest = strings.TrimRight(rest, "\n ")
	last := rest[strings.LastIndexByte(rest, '\n')+1:]
	inner := strings.TrimLeft(last, " \t")
	return len(inner) < len(last) && kindOf(inner) != kindParagraph
}

var samples = [blockKinds]string{"%", "## %", "- %", "1. %", "- x\n  - %", "```\n%\n```", "| % |\n|---|\n| % |", "> %"}

func (m *Markdown) gap(a, b blockKind) int {
	if known := m.gaps[a][b]; known > 0 {
		return int(known) - 1
	}
	const before, after = "beforeword", "afterword"
	out := ansi.Strip(m.Render(strings.ReplaceAll(samples[a], "%", before)+"\n\n"+strings.ReplaceAll(samples[b], "%", after), 80))
	rows := strings.Split(out, "\n")
	last := 0
	for i, row := range rows {
		if strings.Contains(row, before) {
			last = i
		}
	}
	first := slices.IndexFunc(rows, func(row string) bool { return strings.Contains(row, after) })
	gap := 0
	for i := last + 1; i < first; i++ {
		if strings.TrimSpace(rows[i]) == "" {
			gap++
		}
	}
	m.gaps[a][b] = uint8(min(gap, 8) + 1)
	return gap
}

func settled(source string) string {
	source = strings.TrimRight(source, " ")
	at := strings.LastIndexByte(source, '\n') + 1
	last := strings.TrimSpace(source[at:])
	if last != "" && strings.Trim(last, "`#->*+|=_~0123456789.)") == "" && (len(last) < 5 || strings.Trim(last, "`-=*_") == "") {
		if !strings.HasPrefix(last, "```") {
			source = strings.TrimRight(source[:at], " ")
		}
	}
	if strings.HasPrefix(strings.TrimLeft(source, "\n"), "```") || strings.Contains(source, "\n```") {
		return source
	}
	ticks := strings.Count(source, "`")
	if ticks%2 == 1 {
		if strings.HasSuffix(source, "`") {
			return source[:len(source)-1]
		}
		return source + "`"
	}
	if ticks > 0 {
		return source
	}
	if strings.HasSuffix(source, "**") && strings.Count(source, "**")%2 == 1 {
		return strings.TrimRight(source[:len(source)-2], " ")
	}
	if strings.Count(source, "**")%2 == 1 {
		return strings.TrimSuffix(source, "*") + "**"
	}
	return source
}
