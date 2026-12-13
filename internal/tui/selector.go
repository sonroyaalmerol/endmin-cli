package tui

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const selectorHint = "↑↓ navigate • enter select • esc cancel"

type selectorItem struct {
	id     string
	label  string
	detail string
}

type selector struct {
	title   string
	items   []selectorItem
	visible []selectorItem
	query   string
	filter  bool
	cursor  int
	hint    string
}

func newSelector(title string, items []selectorItem, filter bool) *selector {
	s := &selector{title: title, items: items, filter: filter, hint: selectorHint}
	s.refilter()
	return s
}

func (s *selector) setItems(items []selectorItem) {
	s.items = items
	s.cursor = 0
	s.refilter()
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
		labels := make([]string, len(s.items))
		index := make(map[string]selectorItem, len(s.items))
		for i, item := range s.items {
			labels[i] = item.label
			if _, ok := index[item.label]; !ok {
				index[item.label] = item
			}
		}
		matches := rankMatches(s.query, labels, 0)
		s.visible = make([]selectorItem, 0, len(matches))
		for _, label := range matches {
			s.visible = append(s.visible, index[label])
		}
	}
	if s.cursor >= len(s.visible) {
		s.cursor = max(len(s.visible)-1, 0)
	}
}

func (s *selector) view(width int, st styles) string {
	if width <= 0 {
		width = 80
	}
	lines := make([]string, 0, len(s.visible)+3)
	if s.title != "" {
		lines = append(lines, st.accent.Bold(true).Render(s.title))
	}
	for i, item := range s.visible {
		prefix := "  "
		label := st.text.Render(item.label)
		if i == s.cursor {
			prefix = st.accent.Render("> ")
			row := prefix + item.label
			if item.detail != "" {
				row += "  " + item.detail
			}
			lines = append(lines, st.selected.Width(width).Render(row))
			continue
		}
		row := prefix + label
		if item.detail != "" {
			row += "  " + st.dim.Render(item.detail)
		}
		lines = append(lines, row)
	}
	if s.filter && s.query != "" {
		lines = append(lines, st.accent.Render("filter: ")+st.text.Render(s.query))
	}
	lines = append(lines, st.dim.Render(s.hint))
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

func selectorItemsFromStrings(values []string) []selectorItem {
	items := make([]selectorItem, 0, len(values))
	for _, value := range values {
		items = append(items, selectorItem{id: value, label: value})
	}
	return items
}
