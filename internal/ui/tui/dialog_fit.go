package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"charm.land/bubbles/v2/key"
	"github.com/charmbracelet/x/ansi"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// Dialogs fit the rows they are given. What the user must see to answer, the
// options and the keys, is laid out first; the question gets the rows that
// are left and scrolls when it needs more, however small the terminal is.

const (
	// noLimit lays a dialog out as tall as it wants to be.
	noLimit = 0
	// minScrollRows is the least of a long question worth showing beside its
	// options before options start to scroll too.
	minScrollRows = 3
	// fewOptionRows are options that are always shown together when they can
	// be, even when that leaves the question a single row.
	fewOptionRows = 6
	scrollHint    = "pgup/pgdn scroll"
)

// sized is a dialog that fits a height; every dialog of this package is one.
type sized interface {
	// RenderIn lays the dialog out in at most height rows; noLimit for any.
	RenderIn(width, height int) string
}

// scroller is a dialog with a part that can scroll.
type scroller interface {
	// Scroll moves the part by rows and says whether there was any to move.
	Scroll(rows int) bool
}

// renderDialog lays d out in at most height rows.
func renderDialog(d Dialog, width, height int) string {
	if fit, ok := d.(sized); ok {
		return fit.RenderIn(width, height)
	}
	return clipRows(d.Render(width), height)
}

// clipRows is the first height rows of text.
func clipRows(text string, height int) string {
	if height <= noLimit {
		return text
	}
	at := 0
	for range height {
		next := strings.IndexByte(text[at:], '\n')
		if next < 0 {
			return text
		}
		at += next + 1
	}
	return text[:at-1]
}

// pager shows a window of rows and remembers where it is.
type pager struct {
	offset int
	// page and total are of the last window, for the keys to move by.
	page, total int
}

// window is the rows in view when height are free, the last of them saying
// where the window is when there are more.
func (p *pager) window(rows []string, height int, note func(string) string) []string {
	if height <= noLimit || len(rows) <= height {
		if height > noLimit {
			p.offset = 0 // not when only measured, which is without a limit
		}
		p.page, p.total = len(rows), len(rows)
		return rows
	}
	p.page, p.total = max(height-1, 1), len(rows)
	p.offset = min(max(p.offset, 0), p.total-p.page)
	out := append([]string(nil), rows[p.offset:p.offset+p.page]...)
	if height > 1 {
		out = append(out, note(fmt.Sprintf("%d–%d of %d lines · %s", p.offset+1, p.offset+p.page, p.total, scrollHint)))
	}
	return out
}

func (p *pager) scroll(rows int) bool {
	if p.total <= p.page {
		return false
	}
	p.offset = min(max(p.offset+rows, 0), p.total-p.page)
	return true
}

// key moves the pager when msg is a scroll key and there is more to see.
func (p *pager) key(msg tea.KeyPressMsg) bool {
	km := DefaultDialogKeyMap()
	switch {
	case key.Matches(msg, km.PageUp):
		return p.scroll(-max(p.page-1, 1))
	case key.Matches(msg, km.PageDown):
		return p.scroll(max(p.page-1, 1))
	case key.Matches(msg, km.ScrollUp):
		return p.scroll(-1)
	case key.Matches(msg, km.ScrollDown):
		return p.scroll(1)
	}
	return false
}

// shownText is text from outside as a dialog shows it: without escape
// sequences and control characters, which could move the cursor and make a
// question read as another one, and with tabs as spaces.
func shownText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if strings.IndexFunc(text, isControl) < 0 {
		return text
	}
	return strings.Map(func(r rune) rune {
		if isControl(r) {
			return -1
		}
		return r
	}, strings.ReplaceAll(ansi.Strip(text), "\t", "    "))
}

func isControl(r rune) bool {
	return r < ' ' && r != '\n' || r >= 0x7F && r < 0xA0
}

// itemRows is an item of a numbered question, its label wrapped under itself
// so that a long answer can be read whole before it is picked.
func itemRows(item view.Option, selected bool, width int, st *Styles) []string {
	arrow := "  "
	if selected {
		arrow = "→ "
	}
	number, label, found := strings.Cut(item.Label, " ")
	if !found {
		number, label = "", item.Label
	} else {
		number += " "
	}
	lead := arrow + number
	pad := strings.Repeat(" ", ansi.StringWidth(lead))
	rows := WrapRows(shownText(label), max(width-len(pad), 1))
	for i, row := range rows {
		if i == 0 {
			row = lead + row
		} else {
			row = pad + row
		}
		if selected {
			rows[i] = st.Dialog.Selected.Width(width).Render(Fit(row, width))
		} else {
			rows[i] = Fit(st.Dialog.Text.Render(row), width)
		}
	}
	return rows
}

// around picks the rows of blocks to show in height rows so that the block
// at cursor is among them, whole when it fits, with as many after and before
// it as there is room for.
func around(blocks [][]string, cursor, height int) []string {
	if len(blocks) == 0 {
		return nil
	}
	if height <= noLimit {
		height = 1 << 30
	}
	first, last := cursor, cursor
	used := len(blocks[cursor])
	for {
		grown := false
		if first > 0 && used+len(blocks[first-1]) <= height {
			first--
			used += len(blocks[first])
			grown = true
		}
		if last < len(blocks)-1 && used+len(blocks[last+1]) <= height {
			last++
			used += len(blocks[last])
			grown = true
		}
		if !grown {
			break
		}
	}
	out := make([]string, 0, min(used, height))
	for _, block := range blocks[first : last+1] {
		out = append(out, block...)
	}
	return out[:min(len(out), height)]
}

// linkRows is a link over as many rows as it takes. Each row is a hyperlink
// to the whole of it, so a terminal opens or copies all of it from any row.
func linkRows(st *Styles, link string, width int) []string {
	rows := strings.Split(ansi.Hardwrap(link, max(width, 1), true), "\n")
	for n, row := range rows {
		rows[n] = ansi.SetHyperlink(link, "id=signin") + st.Base.Accent.Render(row) + ansi.ResetHyperlink()
	}
	return rows
}
