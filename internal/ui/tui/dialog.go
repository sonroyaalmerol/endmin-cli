package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

type DialogAction interface {
	action()
}

type ActionNone struct{}

type ActionClose struct{}

type ActionCmd struct {
	Cmd tea.Cmd
}

type ActionSelect struct {
	Kind  string
	Value string
	Index int
}

type ActionAnswer struct {
	ID     string
	Value  string
	Cancel bool
}

func (ActionNone) action()   {}
func (ActionClose) action()  {}
func (ActionCmd) action()    {}
func (ActionSelect) action() {}
func (ActionAnswer) action() {}

type Dialog interface {
	ID() string
	HandleMsg(tea.Msg) DialogAction
	Render(width int) string
}

type DialogKeyMap struct {
	Up       key.Binding
	Down     key.Binding
	PageUp   key.Binding
	PageDown key.Binding
	// ScrollUp and ScrollDown move a long question by a line.
	ScrollUp   key.Binding
	ScrollDown key.Binding
	Select     key.Binding
	Cancel     key.Binding
	Backspace  key.Binding
}

var dialogDefaultKeys = DialogKeyMap{
	Up:         key.NewBinding(key.WithKeys("up", "ctrl+p"), key.WithHelp("up", "up")),
	Down:       key.NewBinding(key.WithKeys("down", "ctrl+n"), key.WithHelp("down", "down")),
	PageUp:     key.NewBinding(key.WithKeys("pgup")),
	PageDown:   key.NewBinding(key.WithKeys("pgdown")),
	ScrollUp:   key.NewBinding(key.WithKeys("shift+up")),
	ScrollDown: key.NewBinding(key.WithKeys("shift+down")),
	Select:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "select")),
	Cancel:     key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
	Backspace:  key.NewBinding(key.WithKeys("backspace")),
}

func DefaultDialogKeyMap() DialogKeyMap {
	return dialogDefaultKeys
}

type DialogChrome struct {
	Title string
	Help  string
}

// dialogBody lays out what is between a dialog's title and its hint, in at
// most height rows; noLimit for any. more is what of the title did not fit on
// its line, for the body to show first.
type dialogBody func(inner, height int, more []string) []string

// DialogFrame lays a dialog out in at most height rows: its title on one
// line, its body, and its hint, which goes first when there is no room.
func DialogFrame(st *Styles, width, height int, c DialogChrome, body dialogBody) string {
	total := min(WidthOr(width), DialogMaxWidth)
	inner := InnerWidth(total, st.Dialog.View)
	var title []string
	for _, line := range strings.Split(shownText(c.Title), "\n") {
		if strings.TrimSpace(line) != "" {
			title = append(title, WrapRows(line, inner)...)
		}
	}
	lines := make([]string, 0, 8)
	var more []string
	if len(title) > 0 {
		lines = append(lines, Fit(st.Dialog.Title.Bold(true).Render(title[0]), inner))
		more = title[1:]
	}
	help := collapseHints(inner, c.Help)
	left := noLimit
	if height > noLimit {
		height = max(height-st.Dialog.View.GetVerticalFrameSize(), 1)
		left = height - len(lines)
		if help != "" && left > 2 {
			left--
		} else {
			help = ""
		}
		left = max(left, 1)
	}
	lines = append(lines, body(inner, left, more)...)
	if help != "" {
		lines = append(lines, Fit(st.Dialog.Dim.Render(help), inner))
	}
	if height > noLimit && len(lines) > height {
		// Only a dialog of a row or two is still too tall: what it asks is
		// less use than the answers.
		lines = lines[len(lines)-height:]
	}
	out := st.Dialog.View.Render(strings.Join(lines, "\n"))
	return FitBlock(out, width)
}

// splitRows is block as rows; none when it is empty.
func splitRows(block string) []string {
	if block == "" {
		return nil
	}
	return strings.Split(block, "\n")
}

func collapseHints(width int, text string) string {
	if text == "" {
		return ""
	}
	return Hints(width, " · ", strings.Split(text, " · ")...)
}

type Ask struct {
	st       *Styles
	id       string
	Prompt   string
	Doc      string
	Hint     string
	Secret   bool
	Validate func(string) error
	Value    func() string
	// Link is a web page the answer comes from, with what its keys do.
	Link, Todo         string
	OpenLink, CopyLink func(link string) tea.Cmd
	err                string
	text               pager
}

func NewAsk(st *Styles, id, prompt string, secret bool) *Ask {
	return &Ask{st: st, id: id, Prompt: prompt, Secret: secret}
}

func (a *Ask) ID() string {
	return a.id
}

func (a *Ask) Err() string {
	return a.err
}

func (a *Ask) SetErr(message string) {
	a.err = message
}

func (a *Ask) HandleMsg(msg tea.Msg) DialogAction {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok || a.text.key(press) {
		return ActionNone{}
	}
	km := DefaultDialogKeyMap()
	switch {
	case a.Link != "" && press.String() == "ctrl+y":
		return ActionCmd{Cmd: a.CopyLink(a.Link)}
	case a.Link != "" && press.String() == "ctrl+o":
		return ActionCmd{Cmd: a.OpenLink(a.Link)}
	case key.Matches(press, km.Select):
		value := ""
		if a.Value != nil {
			value = a.Value()
		}
		if a.Validate != nil {
			if err := a.Validate(value); err != nil {
				a.err = err.Error()
				return ActionNone{}
			}
		}
		a.err = ""
		return ActionAnswer{ID: a.id, Value: value}
	case key.Matches(press, km.Cancel):
		return ActionAnswer{ID: a.id, Cancel: true}
	}
	return ActionNone{}
}

func (a *Ask) Render(width int) string { return a.RenderIn(width, noLimit) }

func (a *Ask) Scroll(rows int) bool { return a.text.scroll(rows) }

func (a *Ask) RenderIn(width, height int) string {
	st := a.st
	return DialogFrame(st, width, height, DialogChrome{Title: a.Prompt, Help: a.Hint}, func(inner, height int, more []string) []string {
		text := titleRows(st, more)
		if a.Doc != "" {
			text = append(text, splitRows(FitBlock(st.Base.Dim.Width(inner).Render(shownText(a.Doc)), inner))...)
		}
		if a.Link != "" {
			text = append(text, linkRows(st, a.Link, inner)...)
		}
		var problem []string
		if a.err != "" {
			problem = append(problem, Fit(st.Base.Error.Render(a.err), inner))
		}
		return append(a.text.window(text, roomFor(height, len(problem)), noteIn(st, inner)), problem...)
	})
}

// titleRows are the rows of a title after its first, as the body shows them.
func titleRows(st *Styles, more []string) []string {
	rows := make([]string, 0, len(more)+4)
	for _, row := range more {
		rows = append(rows, st.Dialog.Title.Bold(true).Render(row))
	}
	return rows
}

// roomFor is the rows of height left beside taken others; at least one, and
// noLimit stays noLimit.
func roomFor(height, taken int) int {
	if height <= noLimit {
		return noLimit
	}
	return max(height-taken, 1)
}

func noteIn(st *Styles, inner int) func(string) string {
	return func(note string) string { return Fit(st.Dialog.Dim.Render(note), inner) }
}

const selectorMaxRows = 10

type Selector struct {
	st       *Styles
	id       string
	title    string
	subtitle string
	items    []view.Option
	visible  []view.Option
	query    string
	filter   bool
	cursor   int
	hint     string
	empty    string
	status   string
	maxRows  int
	// body is text shown wrapped above the options, such as a question;
	// wrapped is its rows at wrappedIn columns.
	body      string
	wrapped   []string
	wrappedIn int
	// numbered shows options as 1., 2., … and lets the digit keys pick them.
	numbered bool
	// text scrolls the body when it is longer than there is room for.
	text pager
}

func NewSelector(st *Styles, id, title string, items []view.Option, filter bool) *Selector {
	s := &Selector{st: st, id: id, title: title, items: items, filter: filter, maxRows: selectorMaxRows}
	s.Refilter()
	return s
}

// SetBody shows text wrapped above the options.
func (s *Selector) SetBody(body string) {
	s.body, s.wrapped, s.text = body, nil, pager{}
}

// SetNumbered numbers the options and lets keys 1 to 9 pick one directly.
func (s *Selector) SetNumbered(numbered bool) {
	s.numbered = numbered
}

func (s *Selector) ID() string {
	return s.id
}

func (s *Selector) Title() string {
	return s.title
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

func (s *Selector) Items() []view.Option {
	return append([]view.Option(nil), s.items...)
}

func (s *Selector) Visible() []view.Option {
	return append([]view.Option(nil), s.visible...)
}

func (s *Selector) Cursor() int {
	return s.cursor
}

func (s *Selector) SetCursor(cursor int) {
	s.cursor = cursor
}

func (s *Selector) SetItems(items []view.Option) {
	s.items = items
	s.cursor = 0
	s.Refilter()
}

func (s *Selector) SetItemsKeep(items []view.Option) {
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

func (s *Selector) Selected() (view.Option, bool) {
	if s.cursor < 0 || s.cursor >= len(s.visible) {
		return view.Option{}, false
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

// Scroll moves the question by rows; see scroller.
func (s *Selector) Scroll(rows int) bool { return s.text.scroll(rows) }

func (s *Selector) update(msg tea.KeyPressMsg) (*view.Option, bool, bool) {
	// A question too long to show whole has the page keys; a list has them
	// otherwise.
	if s.text.key(msg) {
		return nil, false, true
	}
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
	if index, ok := s.digit(msg.Text); ok {
		s.cursor = index
		item := s.visible[index]
		return &item, false, true
	}
	if s.filter && msg.Text != "" {
		s.query += msg.Text
		s.cursor = 0
		s.Refilter()
		return nil, false, true
	}
	return nil, false, false
}

// digit is the option a number key picks in a numbered selector.
func (s *Selector) digit(text string) (int, bool) {
	if !s.numbered || s.filter || len(text) != 1 || text[0] < '1' || text[0] > '9' {
		return 0, false
	}
	index := int(text[0] - '1')
	return index, index < len(s.visible)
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
		s.visible = append([]view.Option(nil), s.items...)
	} else {
		s.visible = view.Filter(s.query, s.items)
	}
	if s.cursor >= len(s.visible) {
		s.cursor = max(len(s.visible)-1, 0)
	}
}

func (s *Selector) Render(width int) string { return s.RenderIn(width, noLimit) }

// RenderIn lays the selector out in at most height rows. The options come
// first, then the question, which scrolls in what is left; the subtitle,
// count, details and status go when there is no room for them.
func (s *Selector) RenderIn(width, height int) string {
	st := s.st
	return DialogFrame(st, width, height, DialogChrome{Title: s.title, Help: s.hint}, func(inner, height int, more []string) []string {
		text := titleRows(st, more)
		if s.body != "" {
			text = append(text, s.bodyRows(inner)...)
		}
		var search []string
		if s.filter {
			field := st.Dialog.Accent.Render("> ")
			if s.query == "" {
				field += st.Dialog.Dim.Render("type to search")
			} else {
				field += st.Dialog.Text.Render(s.query)
			}
			search = append(search, Fit(field, inner))
		}
		blocks := s.blocks(inner)
		want := 0
		for _, block := range blocks {
			want += len(block)
		}
		want = max(want, 1)

		room := func(rows int) int { return height - len(search) - rows }
		limited := height > noLimit
		options := noLimit
		if limited {
			// The question keeps a few rows however many options there are.
			keep := min(len(text), minScrollRows)
			if want <= fewOptionRows {
				keep = min(keep, room(want))
			}
			keep = max(min(keep, room(1)), 0)
			options = min(want, max(room(keep), 1))
		}
		list := around(blocks, s.cursorIn(blocks), options)
		if len(s.visible) == 0 && s.empty != "" {
			list = []string{Fit(st.Dialog.Dim.Render(s.empty), inner)}
		}
		left := noLimit
		if limited {
			left = max(room(len(list)), 0)
		}
		// extra is a part that is shown only when all of it fits beside the
		// question.
		extra := func(rows []string) []string {
			if limited {
				if left < len(rows)+len(text) {
					return nil
				}
				left -= len(rows)
			}
			return rows
		}
		var subtitle, gap, count, doc, status []string
		if s.subtitle != "" {
			subtitle = extra(splitRows(FitBlock(st.Dialog.Dim.Width(inner).Render(s.subtitle), inner)))
		}
		if len(s.visible) > 0 && (len(list) < want || len(s.visible) > s.rows() || s.filter) {
			count = extra([]string{Fit(st.Dialog.Dim.Render(fmt.Sprintf("(%d/%d)", s.cursor+1, len(s.visible))), inner)})
		}
		if s.body != "" {
			gap = extra([]string{""})
		}
		if s.status != "" {
			status = extra([]string{Fit(st.Dialog.Dim.Render(s.status), inner)})
		}
		if item, ok := s.Selected(); ok && item.Doc != "" {
			doc = extra(splitRows(FitBlock(st.Dialog.Dim.Width(inner).Render(item.Doc), inner)))
		}
		if limited && left == 0 {
			text = nil
		}
		out := s.text.window(text, left, noteIn(st, inner))
		for _, part := range [][]string{gap, subtitle, search, list, count, doc, status} {
			out = append(out, part...)
		}
		return out
	})
}

// bodyRows are the question's rows: its first paragraph, which asks, stands
// out from what follows, such as a diff.
func (s *Selector) bodyRows(inner int) []string {
	if s.wrapped != nil && s.wrappedIn == inner {
		return s.wrapped
	}
	st := s.st
	ask, rest, more := strings.Cut(strings.Trim(shownText(s.body), "\n"), "\n\n")
	rows := splitRows(FitBlock(st.Dialog.Text.Bold(true).Width(inner).Render(ask), inner))
	if more {
		rows = append(rows, "")
		for _, row := range WrapRows(strings.Trim(rest, "\n"), inner) {
			rows = append(rows, st.Dialog.Text.Render(row))
		}
	}
	s.wrapped, s.wrappedIn = rows, inner
	return rows
}

func (s *Selector) rows() int {
	if s.maxRows <= 0 {
		return selectorMaxRows
	}
	return s.maxRows
}

// span is the range of visible items a list shows around the cursor.
func (s *Selector) span() (int, int) {
	start := 0
	if s.cursor >= s.rows() {
		start = s.cursor - s.rows() + 1
	}
	if start > len(s.visible)-s.rows() {
		start = max(len(s.visible)-s.rows(), 0)
	}
	return start, min(start+s.rows(), len(s.visible))
}

// cursorIn is the cursor's place among blocks.
func (s *Selector) cursorIn(blocks [][]string) int {
	start, _ := s.span()
	return min(max(s.cursor-start, 0), max(len(blocks)-1, 0))
}

// blocks are the rows of each item the list shows.
func (s *Selector) blocks(inner int) [][]string {
	reserveCurrent := false
	labelWidth := 0
	for _, item := range s.visible {
		reserveCurrent = reserveCurrent || item.Current
		labelWidth = max(labelWidth, lipgloss.Width(item.Label))
	}
	labelWidth = min(labelWidth, max(inner*2/5, 1))
	start, end := s.span()
	blocks := make([][]string, 0, end-start)
	for i := start; i < end; i++ {
		item := s.visible[i]
		if s.numbered {
			item.Label = fmt.Sprintf("%d. %s", i+1, item.Label)
			blocks = append(blocks, itemRows(item, i == s.cursor, inner, s.st))
			continue
		}
		block := []string{renderSelectorItem(item, i == s.cursor, labelWidth, reserveCurrent, inner, s.st)}
		if item.Group != "" && s.query == "" {
			block = append([]string{Fit(s.st.Dialog.Accent.Bold(true).Render(item.Group), inner)}, block...)
			if i > 0 {
				block = append([]string{""}, block...)
			}
		}
		blocks = append(blocks, block)
	}
	return blocks
}

func renderSelectorItem(item view.Option, selected bool, labelWidth int, reserveCurrent bool, width int, st *Styles) string {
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
	value := item.Detail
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
