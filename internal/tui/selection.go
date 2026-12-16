package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Selecting text with the mouse works on the rows as they were when the
// button went down. The transcript goes on behind them, so what is
// highlighted is always what is under the mouse, and what is copied is always
// what was highlighted, even while a reply streams in.

// cell is a place in the transcript: a row of it and a column on screen.
type cell struct {
	row int
	col int
}

type selection struct {
	anchor, end cell
	// rows are the transcript's rows, and top the first one in view; nil
	// while nothing is selected.
	rows []string
	top  int
	// spans say which item each row is of, and items are those.
	spans   []Span
	items   []ListItem
	dragged bool
}

func (s *selection) active() bool { return s.rows != nil }

// bounds are the first and last cell of the selection, in reading order.
func (s *selection) bounds() (cell, cell) {
	start, stop := s.anchor, s.end
	if stop.row < start.row || stop.row == start.row && stop.col < start.col {
		start, stop = stop, start
	}
	return start, stop
}

// span is the columns of row that are selected, from up to but not with to;
// ok is false for a row that has none.
func (s *selection) span(row int) (from, to int, ok bool) {
	start, stop := s.bounds()
	if row < start.row || row > stop.row || row < 0 || row >= len(s.rows) {
		return 0, 0, false
	}
	from, to = 0, ansi.StringWidth(s.rows[row])
	if row == start.row {
		from = start.col
	}
	if row == stop.row {
		to = min(to, stop.col+1)
	}
	return from, to, from < to
}

func (s *selection) scroll(delta, height int) {
	s.top = clamp(s.top+delta, 0, max(len(s.rows)-height, 0))
}

// view is the rows in view with the selection highlighted; nil when nothing
// is selected, which leaves the view to the transcript.
func (s *selection) view(height int) []string {
	if !s.active() || !s.dragged {
		return nil
	}
	top := clamp(s.top, 0, max(len(s.rows)-height, 0))
	out := append(make([]string, 0, height), s.rows[top:min(top+height, len(s.rows))]...)
	for i := range out {
		if from, to, ok := s.span(top + i); ok {
			out[i] = highlight(out[i], from, to)
		}
	}
	return out
}

// raw are the selected rows as they are highlighted; first is the row of the
// first one.
func (s *selection) raw() (rows []string, first int) {
	start, stop := s.bounds()
	first = max(start.row, 0)
	for row := first; row <= min(stop.row, len(s.rows)-1); row++ {
		line := ""
		if from, to, ok := s.span(row); ok {
			line = ansi.Strip(ansi.Cut(s.rows[row], from, to))
		}
		rows = append(rows, strings.TrimRight(line, " "))
	}
	return rows, first
}

// text is what is selected as it is copied: the words as they were written,
// not as they were laid out. The margin and markers the transcript adds go,
// and a line that was only wrapped to fit the screen is one line again. The
// message itself says which breaks are its own, so code stays as it is.
func (s *selection) text() string {
	rows, first := s.raw()
	start, _ := s.bounds()
	for i, row := range rows {
		for _, marker := range []string{assistantMarker, thinkingMarker} {
			if rest, ok := strings.CutPrefix(strings.TrimLeft(row, " "), marker+" "); ok {
				rows[i] = strings.Repeat(" ", ansi.StringWidth(row)-ansi.StringWidth(rest)) + rest
			}
		}
	}
	// The margin is what every row has in front, but for a first row that is
	// selected from its middle.
	margin := -1
	for i, row := range rows {
		if row != "" && (i > 0 || start.col == 0) {
			if n := len(row) - len(strings.TrimLeft(row, " ")); margin < 0 || n < margin {
				margin = n
			}
		}
	}
	for i, row := range rows {
		lead := len(row) - len(strings.TrimLeft(row, " "))
		switch {
		case i == 0 && start.col > 0 && margin >= 0:
			rows[i] = row[min(lead, max(margin-start.col, 0)):]
		case i == 0 && len(rows) == 1:
			rows[i] = row[lead:]
		default:
			rows[i] = row[min(lead, max(margin, 0)):]
		}
	}
	var out []byte
	blank := 0
	for i, row := range rows {
		if row == "" {
			blank++
			continue
		}
		if i > 0 && len(out) > 0 {
			source := s.source(first + i)
			glue, wrapped := "", false
			if blank == 0 {
				glue, wrapped = wrappedIn(source, rows[i-1], row)
			}
			switch {
			case wrapped:
				out = append(out, glue...)
				row = strings.TrimLeft(row, " ")
			case blank > 1 && !strings.Contains(source, "\n\n\n"):
				out = append(out, "\n\n"...)
			default:
				out = append(out, strings.Repeat("\n", blank+1)...)
			}
		}
		blank = 0
		out = append(out, row...)
	}
	return base.Own(out)
}

// source is what the item of a row was written as, with the characters that
// only mark up text left out; empty when the item does not say.
func (s *selection) source(row int) string {
	for _, span := range s.spans {
		if row >= span.Start && row < span.End && span.Index < len(s.items) {
			if item, ok := s.items[span.Index].(interface{ Text() string }); ok {
				return unmarked(item.Text())
			}
		}
	}
	return ""
}

var markup = strings.NewReplacer("*", "", "`", "", "_", "", "\t", "    ")

func unmarked(text string) string { return markup.Replace(text) }

// wrappedIn says whether a break between two rows is not in source, which
// has them on one line, and what is between them there: a space, or nothing
// where a long word was cut.
func wrappedIn(source, before, after string) (string, bool) {
	before, after = unmarked(before), strings.TrimLeft(unmarked(after), " ")
	if source == "" || before == "" || after == "" {
		return "", false
	}
	// A few words on either side are enough to find the place.
	const near = 24
	if cut := len(before) - near; cut > 0 {
		if at := strings.IndexByte(before[cut:], ' '); at >= 0 {
			cut += at + 1
		}
		before = strings.ToValidUTF8(before[cut:], "")
	}
	if len(after) > near {
		if at := strings.LastIndexByte(after[:near], ' '); at > 0 {
			after = after[:at]
		} else {
			after = strings.ToValidUTF8(after[:near], "")
		}
	}
	for _, glue := range []string{" ", ""} {
		if strings.Contains(source, before+glue+after) {
			return glue, true
		}
	}
	return "", false
}

// highlight reverses the columns from up to to of line. The part loses its
// own colors: a style that ends within it would end the highlight too.
func highlight(line string, from, to int) string {
	mid := ansi.Strip(ansi.Cut(line, from, to))
	return ansi.Cut(line, 0, from) + "\x1b[0;7m" + mid + "\x1b[0m" + ansi.Cut(line, to, ansi.StringWidth(line))
}

func (a *ui) clearSelection() { a.sel = selection{} }

func (a *ui) mousePress(mouse tea.Mouse) tea.Cmd {
	if mouse.Button != tea.MouseLeft || a.overlay.Top() != nil {
		return nil
	}
	if mouse.Y < 0 || mouse.Y >= a.viewH {
		return nil
	}
	top := a.viewportTop()
	at := cell{row: top + mouse.Y, col: clamp(mouse.X, 0, max(a.width-1, 0))}
	rows, spans, _ := a.tr.rowSpans(a.width)
	a.sel = selection{anchor: at, end: at, top: top, rows: append(make([]string, 0, len(rows)+1), rows...),
		spans: append([]Span(nil), spans...), items: append([]ListItem(nil), a.tr.l.Items()...)}
	return nil
}

func (a *ui) mouseMotion(mouse tea.Mouse) tea.Cmd {
	if !a.sel.active() {
		return nil
	}
	a.sel.end = cell{
		row: a.sel.top + clamp(mouse.Y, 0, max(a.viewH-1, 0)),
		col: clamp(mouse.X, 0, max(a.width-1, 0)),
	}
	if a.sel.end != a.sel.anchor {
		a.sel.dragged = true
	}
	return nil
}

func (a *ui) mouseRelease(tea.Mouse) tea.Cmd {
	if !a.sel.active() {
		return nil
	}
	done := a.sel
	a.clearSelection()
	if !done.dragged {
		return a.toggleRow(done.anchor.row)
	}
	if text := done.text(); text != "" {
		return tea.SetClipboard(text)
	}
	return nil
}
