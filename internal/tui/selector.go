package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

const (
	selectorHint    = "↑↓ navigate · enter select · esc cancel"
	selectorMaxRows = 10
)

type selectorItem struct {
	id      string
	label   string
	detail  string
	value   string
	tag     string
	current bool
	doc     string
	search  string
}

type selector struct {
	title    string
	subtitle string
	items    []selectorItem
	visible  []selectorItem
	query    string
	filter   bool
	cursor   int
	hint     string
	empty    string
	status   string
	maxRows  int
}

func newSelector(title string, items []selectorItem, filter bool) *selector {
	s := &selector{title: title, items: items, filter: filter, hint: selectorHint, maxRows: selectorMaxRows}
	s.refilter()
	return s
}

func (s *selector) setItems(items []selectorItem) {
	s.items = items
	s.cursor = 0
	s.refilter()
}

func (s *selector) setItemsKeep(items []selectorItem) {
	id := ""
	if item, ok := s.selected(); ok {
		id = item.id
	}
	s.items = items
	s.refilter()
	if id != "" {
		for i, item := range s.visible {
			if item.id == id {
				s.cursor = i
				return
			}
		}
	}
	if s.cursor >= len(s.visible) {
		s.cursor = max(len(s.visible)-1, 0)
	}
}

func (s *selector) selected() (selectorItem, bool) {
	if s.cursor < 0 || s.cursor >= len(s.visible) {
		return selectorItem{}, false
	}
	return s.visible[s.cursor], true
}

func (s *selector) setCursorID(id string) {
	for i, item := range s.visible {
		if item.id == id {
			s.cursor = i
			return
		}
	}
}

func (s *selector) update(msg tea.KeyPressMsg) (*selectorItem, bool, bool) {
	switch msg.String() {
	case "up", "ctrl+p":
		s.move(-1)
		return nil, false, true
	case "down", "ctrl+n":
		s.move(1)
		return nil, false, true
	case "pgup":
		s.move(-10)
		return nil, false, true
	case "pgdown":
		s.move(10)
		return nil, false, true
	case "enter":
		item, ok := s.selected()
		if !ok {
			return nil, false, true
		}
		return &item, false, true
	case "esc":
		return nil, true, true
	case "backspace":
		if !s.filter || s.query == "" {
			return nil, false, false
		}
		runes := []rune(s.query)
		s.query = string(runes[:len(runes)-1])
		s.cursor = 0
		s.refilter()
		return nil, false, true
	}
	if s.filter && msg.Text != "" {
		s.query += msg.Text
		s.cursor = 0
		s.refilter()
		return nil, false, true
	}
	return nil, false, false
}

func (s *selector) move(delta int) {
	count := len(s.visible)
	if count == 0 {
		s.cursor = 0
		return
	}
	s.cursor = (s.cursor + delta) % count
	if s.cursor < 0 {
		s.cursor += count
	}
}

func (s *selector) refilter() {
	if !s.filter || s.query == "" {
		s.visible = append([]selectorItem(nil), s.items...)
	} else {
		s.visible = rankSelectorItems(s.query, s.items)
	}
	if s.cursor >= len(s.visible) {
		s.cursor = max(len(s.visible)-1, 0)
	}
}

func rankSelectorItems(query string, items []selectorItem) []selectorItem {
	haystack := make([]string, len(items))
	index := make(map[string][]int, len(items))
	for i, item := range items {
		text := item.label
		if item.search != "" {
			text += " " + item.search
		}
		haystack[i] = text
		index[text] = append(index[text], i)
	}
	matches := rankMatches(query, haystack, len(haystack))
	out := make([]selectorItem, 0, len(matches))
	for _, match := range matches {
		list := index[match]
		if len(list) == 0 {
			continue
		}
		out = append(out, items[list[0]])
		index[match] = list[1:]
	}
	return out
}

func (s *selector) view(width int, st styles.Styles) string {
	if width <= 0 {
		width = 80
	}
	maxRows := s.maxRows
	if maxRows <= 0 {
		maxRows = selectorMaxRows
	}
	reserveCurrent := false
	labelWidth := 0
	for _, item := range s.visible {
		if item.current {
			reserveCurrent = true
		}
		labelWidth = max(labelWidth, lipgloss.Width(item.label))
	}
	limit := max(width*2/5, 1)
	if labelWidth > limit {
		labelWidth = limit
	}
	lines := make([]string, 0, maxRows+8)
	if s.title != "" {
		lines = append(lines, st.Dialog.Title.Bold(true).Render(s.title))
	}
	if s.subtitle != "" {
		lines = append(lines, st.Dialog.Dim.Render(s.subtitle))
	}
	if s.filter {
		field := st.Dialog.Accent.Render("> ")
		if s.query == "" {
			field += st.Dialog.Dim.Render("type to search")
		} else {
			field += st.Dialog.Text.Render(s.query)
		}
		lines = append(lines, field)
	}
	start := 0
	if s.cursor >= maxRows {
		start = s.cursor - maxRows + 1
	}
	if start > len(s.visible)-maxRows {
		start = max(len(s.visible)-maxRows, 0)
	}
	end := min(start+maxRows, len(s.visible))
	for i := start; i < end; i++ {
		lines = append(lines, renderSelectorItem(s.visible[i], i == s.cursor, labelWidth, reserveCurrent, width, st))
	}
	if len(s.visible) == 0 && s.empty != "" {
		lines = append(lines, st.Dialog.Dim.Render(s.empty))
	}
	if len(s.visible) > 0 && (len(s.visible) > maxRows || s.filter) {
		lines = append(lines, st.Dialog.Dim.Render(fmt.Sprintf("(%d/%d)", s.cursor+1, len(s.visible))))
	}
	if item, ok := s.selected(); ok && item.doc != "" {
		lines = append(lines, st.Dialog.Dim.Width(width).Render(item.doc))
	}
	if s.status != "" {
		lines = append(lines, st.Dialog.Dim.Render(s.status))
	}
	lines = append(lines, st.Dialog.Dim.Render(s.hint))
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

func renderSelectorItem(item selectorItem, selected bool, labelWidth int, reserveCurrent bool, width int, st styles.Styles) string {
	arrow := "  "
	if selected {
		arrow = "→ "
	}
	check := ""
	if reserveCurrent {
		if item.current {
			check = "✓ "
		} else {
			check = "  "
		}
	}
	value := item.value
	if value == "" {
		value = item.detail
	}
	label := item.label
	if pad := labelWidth - lipgloss.Width(label); pad > 0 {
		label += strings.Repeat(" ", pad)
	}
	if selected {
		row := arrow + check + label
		if value != "" {
			row += "  " + value
		}
		if item.tag != "" {
			row += "  " + item.tag
		}
		return st.Dialog.Selected.Width(width).Render(row)
	}
	row := arrow
	if check != "" {
		if item.current {
			row += st.Dialog.Success.Render(check)
		} else {
			row += check
		}
	}
	row += st.Dialog.Text.Render(label)
	if value != "" {
		row += "  " + st.Dialog.Dim.Render(value)
	}
	if item.tag != "" {
		row += "  " + st.Dialog.Muted.Render(item.tag)
	}
	return row
}

func selectorItemsFromStrings(values []string) []selectorItem {
	items := make([]selectorItem, 0, len(values))
	for _, value := range values {
		items = append(items, selectorItem{id: value, label: value})
	}
	return items
}
