package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	SelectorHint    = "↑↓ navigate · enter select · esc cancel"
	selectorMaxRows = 10
)

type Selector struct {
	st       *Styles
	id       string
	title    string
	subtitle string
	items    []DialogItem
	visible  []DialogItem
	query    string
	filter   bool
	cursor   int
	hint     string
	empty    string
	status   string
	maxRows  int
}

func NewSelector(st *Styles, id, title string, items []DialogItem, filter bool) *Selector {
	s := &Selector{st: st, id: id, title: title, items: items, filter: filter, hint: SelectorHint, maxRows: selectorMaxRows}
	s.Refilter()
	return s
}

func (s *Selector) ID() string {
	return s.id
}

func (s *Selector) Title() string {
	return s.title
}

func (s *Selector) SetTitle(title string) {
	s.title = title
}

func (s *Selector) SetSubtitle(subtitle string) {
	s.subtitle = subtitle
}

func (s *Selector) SetHint(hint string) {
	s.hint = hint
}

func (s *Selector) SetEmpty(empty string) {
	s.empty = empty
}

func (s *Selector) SetStatus(status string) {
	s.status = status
}

func (s *Selector) Filter() bool {
	return s.filter
}

func (s *Selector) Query() string {
	return s.query
}

func (s *Selector) SetQuery(query string) {
	s.query = query
}

func (s *Selector) Refilter() {
	s.refilter()
}

func (s *Selector) Items() []DialogItem {
	return append([]DialogItem(nil), s.items...)
}

func (s *Selector) Visible() []DialogItem {
	return append([]DialogItem(nil), s.visible...)
}

func (s *Selector) Cursor() int {
	return s.cursor
}

func (s *Selector) SetCursor(cursor int) {
	s.cursor = cursor
}

func (s *Selector) SetItems(items []DialogItem) {
	s.items = items
	s.cursor = 0
	s.Refilter()
}

func (s *Selector) SetItemsKeep(items []DialogItem) {
	id := ""
	if item, ok := s.Selected(); ok {
		id = item.ID
	}
	s.items = items
	s.Refilter()
	if id != "" {
		for i, item := range s.visible {
			if item.ID == id {
				s.cursor = i
				return
			}
		}
	}
	if s.cursor >= len(s.visible) {
		s.cursor = max(len(s.visible)-1, 0)
	}
}

func (s *Selector) Selected() (DialogItem, bool) {
	if s.cursor < 0 || s.cursor >= len(s.visible) {
		return DialogItem{}, false
	}
	return s.visible[s.cursor], true
}

func (s *Selector) SetCursorID(id string) {
	for i, item := range s.visible {
		if item.ID == id {
			s.cursor = i
			return
		}
	}
}

func (s *Selector) HandleMsg(msg tea.Msg) DialogAction {
	key, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	item, closed, handled := s.update(key)
	if !handled {
		return ActionNone{}
	}
	if closed {
		return ActionClose{}
	}
	if item != nil {
		return ActionSelect{Kind: s.id, Value: item.ID, Index: s.cursor}
	}
	return ActionNone{}
}

func (s *Selector) update(msg tea.KeyPressMsg) (*DialogItem, bool, bool) {
	km := DefaultDialogKeyMap()
	switch {
	case key.Matches(msg, km.Up):
		s.move(-1)
		return nil, false, true
	case key.Matches(msg, km.Down):
		s.move(1)
		return nil, false, true
	case key.Matches(msg, km.PageUp):
		s.move(-10)
		return nil, false, true
	case key.Matches(msg, km.PageDown):
		s.move(10)
		return nil, false, true
	case key.Matches(msg, km.Select):
		item, ok := s.Selected()
		if !ok {
			return nil, false, true
		}
		return &item, false, true
	case key.Matches(msg, km.Cancel):
		return nil, true, true
	case key.Matches(msg, km.Backspace):
		if !s.filter || s.query == "" {
			return nil, false, false
		}
		runes := []rune(s.query)
		s.query = string(runes[:len(runes)-1])
		s.cursor = 0
		s.Refilter()
		return nil, false, true
	}
	if s.filter && msg.Text != "" {
		s.query += msg.Text
		s.cursor = 0
		s.Refilter()
		return nil, false, true
	}
	return nil, false, false
}

func (s *Selector) move(delta int) {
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

func (s *Selector) refilter() {
	if !s.filter || s.query == "" {
		s.visible = append([]DialogItem(nil), s.items...)
	} else {
		s.visible = rankSelectorItems(s.query, s.items)
	}
	if s.cursor >= len(s.visible) {
		s.cursor = max(len(s.visible)-1, 0)
	}
}

func rankSelectorItems(query string, items []DialogItem) []DialogItem {
	haystack := make([]string, len(items))
	index := make(map[string][]int, len(items))
	for i, item := range items {
		text := item.Label
		if item.Search != "" {
			text += " " + item.Search
		}
		haystack[i] = text
		index[text] = append(index[text], i)
	}
	matches := RankMatches(query, haystack, len(haystack))
	out := make([]DialogItem, 0, len(matches))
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

func (s *Selector) Render(width int) string {
	st := s.st
	return DialogFrame(st, width, DialogChrome{Title: s.title, Help: s.hint}, func(inner int) string {
		maxRows := s.maxRows
		if maxRows <= 0 {
			maxRows = selectorMaxRows
		}
		reserveCurrent := false
		labelWidth := 0
		for _, item := range s.visible {
			if item.Current {
				reserveCurrent = true
			}
			labelWidth = max(labelWidth, lipgloss.Width(item.Label))
		}
		limit := max(inner*2/5, 1)
		if labelWidth > limit {
			labelWidth = limit
		}
		lines := make([]string, 0, maxRows+8)
		if s.subtitle != "" {
			lines = append(lines, Fit(st.Dialog.Dim.Render(s.subtitle), inner))
		}
		if s.filter {
			field := st.Dialog.Accent.Render("> ")
			if s.query == "" {
				field += st.Dialog.Dim.Render("type to search")
			} else {
				field += st.Dialog.Text.Render(s.query)
			}
			lines = append(lines, Fit(field, inner))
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
			lines = append(lines, renderSelectorItem(s.visible[i], i == s.cursor, labelWidth, reserveCurrent, inner, st))
		}
		if len(s.visible) == 0 && s.empty != "" {
			lines = append(lines, Fit(st.Dialog.Dim.Render(s.empty), inner))
		}
		if len(s.visible) > 0 && (len(s.visible) > maxRows || s.filter) {
			lines = append(lines, Fit(st.Dialog.Dim.Render(fmt.Sprintf("(%d/%d)", s.cursor+1, len(s.visible))), inner))
		}
		if item, ok := s.Selected(); ok && item.Doc != "" {
			lines = append(lines, FitBlock(st.Dialog.Dim.Width(inner).Render(item.Doc), inner))
		}
		if s.status != "" {
			lines = append(lines, Fit(st.Dialog.Dim.Render(s.status), inner))
		}
		return strings.Join(lines, "\n")
	})
}

func renderSelectorItem(item DialogItem, selected bool, labelWidth int, reserveCurrent bool, width int, st *Styles) string {
	arrow := "  "
	if selected {
		arrow = "→ "
	}
	check := ""
	if reserveCurrent {
		if item.Current {
			check = "✓ "
		} else {
			check = "  "
		}
	}
	value := item.Value
	if value == "" {
		value = item.Detail
	}
	label := item.Label
	if pad := labelWidth - lipgloss.Width(label); pad > 0 {
		label += strings.Repeat(" ", pad)
	}
	gap := strings.Repeat(" ", ColumnGap)
	if selected {
		row := arrow + check + label
		if value != "" {
			row += gap + value
		}
		if item.Tag != "" {
			row += gap + item.Tag
		}
		return st.Dialog.Selected.Width(width).Render(Fit(row, width))
	}
	row := arrow
	if check != "" {
		if item.Current {
			row += st.Dialog.Success.Render(check)
		} else {
			row += check
		}
	}
	row += st.Dialog.Text.Render(label)
	if value != "" {
		row += gap + st.Dialog.Dim.Render(value)
	}
	if item.Tag != "" {
		row += gap + st.Dialog.Muted.Render(item.Tag)
	}
	return Fit(row, width)
}

func DialogItemsFromStrings(values []string) []DialogItem {
	items := make([]DialogItem, 0, len(values))
	for _, value := range values {
		items = append(items, DialogItem{ID: value, Label: value})
	}
	return items
}
