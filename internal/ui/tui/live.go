package tui

import (
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// liveMarkdown renders markdown that grows at its end, as a message does
// while it streams: each block that is complete is rendered once and kept, so
// a frame renders only the block still growing, whatever the length of the
// message. It looks as the finished message will: blocks stand as far apart,
// syntax that is only half there is not shown raw, and no row that was shown
// goes away again, so the text does not jump while it is read.
type liveMarkdown struct {
	width int
	// end is how much of the text the kept blocks cover; it is always at
	// the start of a block outside a code fence.
	end   int
	parts []livePart
	// rows are the screen rows of the parts, laid out by the last finish
	// the transcript gave, for the width it gave it.
	rows      [][]string
	rowsWidth int
	// tallest is the most rows shown, for the text so far.
	tallest int
	shown   int
}

type livePart struct {
	text string
	kind blockKind
	// end is where the part ends in the message.
	end int
}

// LiveRows are the screen rows of a message that is still streaming: the
// rows of each finished block are made once and kept, and only the block
// still growing is laid out again. finish lays a block out in rows, line by
// line, as the transcript does with every block. False when the message is
// final, which the transcript lays out whole, once.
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
	marker := i.common.Styles.Base.Text.Render(assistantMarker)
	block := func(n int, part livePart) []string {
		if n == 0 {
			return finish(hang(marker, part.text))
		}
		gap := i.md.gap(l.parts[n-1].kind, part.kind)
		return finish(strings.Repeat("\n", gap) + Indent(part.text, markerCols))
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

// sync renders the blocks of text that are complete and not kept yet. A text
// that got shorter drops only the parts past its end.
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

// nextBlock is where the block after the first one of text starts; negative
// while the first may still go on. A blank line ends a block, except in a
// code fence and where an indented line follows, which still belongs to it.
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

// trimBlank cuts the blank rows around a rendered block.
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
	kindNested // a list that ends in a list of its own
	kindFence
	kindTable
	kindQuote
	blockKinds
)

// kindOf tells what a block of markdown is by how it starts.
func kindOf(source string) blockKind {
	source = strings.TrimLeft(source, "\n")
	line, rest, _ := strings.Cut(source, "\n")
	trimmed := strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(trimmed, "```"):
		return kindFence
	case strings.HasPrefix(trimmed, "#"):
		// Text right under a heading is what the next block follows.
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

// endsNested says whether the rest of a list ends in an item further in.
func endsNested(rest string) bool {
	rest = strings.TrimRight(rest, "\n ")
	last := rest[strings.LastIndexByte(rest, '\n')+1:]
	inner := strings.TrimLeft(last, " \t")
	return len(inner) < len(last) && kindOf(inner) != kindParagraph
}

// samples are a block of each kind around the word %.
var samples = [blockKinds]string{"%", "## %", "- %", "1. %", "- x\n  - %", "```\n%\n```", "| % |\n|---|\n| % |", "> %"}

// gap is how many blank rows a whole message has between a block of kind a
// and one of kind b: the style decides, so it is measured once for each pair.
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

// settled is the source of a block that is still being written, without what
// would look different once more of it is there: a last line that is only
// the start of a marker waits, and emphasis or code that was opened is closed.
func settled(source string) string {
	source = strings.TrimRight(source, " ")
	at := strings.LastIndexByte(source, '\n') + 1
	last := strings.TrimSpace(source[at:])
	if last != "" && strings.Trim(last, "`#->*+|=_~0123456789.)") == "" && (len(last) < 5 || strings.Trim(last, "`-=*_") == "") {
		// "```" opens a block that has nothing to show yet, or closes one.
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
		return source // a "**" may be in the code
	}
	if strings.HasSuffix(source, "**") && strings.Count(source, "**")%2 == 1 {
		return strings.TrimRight(source[:len(source)-2], " ")
	}
	if strings.Count(source, "**")%2 == 1 {
		return strings.TrimSuffix(source, "*") + "**"
	}
	return source
}
