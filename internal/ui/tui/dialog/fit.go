package dialog

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"charm.land/bubbles/v2/key"
	"github.com/charmbracelet/x/ansi"
	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	NoLimit       = 0
	minScrollRows = 3
	fewOptionRows = 6
	scrollHint    = "pgup/pgdn scroll"
)

type sized interface {
	RenderIn(width, height int) string
}

type Scroller interface {
	Scroll(rows int) bool
}

func RenderDialog(d Dialog, width, height int) string {
	if fit, ok := d.(sized); ok {
		return fit.RenderIn(width, height)
	}
	return clipRows(d.Render(width), height)
}

func clipRows(text string, height int) string {
	if height <= NoLimit {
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

type pager struct {
	offset      int
	page, total int
}

func (p *pager) window(rows []string, height int, note func(string) string) []string {
	if height <= NoLimit || len(rows) <= height {
		if height > NoLimit {
			p.offset = 0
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

func ShownText(text string) string {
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

func itemRows(item view.Option, selected bool, width int, st *stylepkg.Styles) []string {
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
	rows := stylepkg.WrapRows(ShownText(label), max(width-len(pad), 1))
	for i, row := range rows {
		if i == 0 {
			row = lead + row
		} else {
			row = pad + row
		}
		if selected {
			rows[i] = st.Dialog.Selected.Width(width).Render(stylepkg.Fit(row, width))
		} else {
			rows[i] = stylepkg.Fit(st.Dialog.Text.Render(row), width)
		}
	}
	return rows
}

func around(blocks [][]string, cursor, height int) []string {
	if len(blocks) == 0 {
		return nil
	}
	if height <= NoLimit {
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

func linkRows(st *stylepkg.Styles, link string, width int) []string {
	rows := strings.Split(ansi.Hardwrap(link, max(width, 1), true), "\n")
	for n, row := range rows {
		rows[n] = ansi.SetHyperlink(link, "id=signin") + st.Base.Accent.Render(row) + ansi.ResetHyperlink()
	}
	return rows
}
