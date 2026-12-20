package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	maxCompletions = 5
	minDetailWidth = 12
)

// completer offers what the word at the cursor may become: one of the
// composer's options for a command, which are here already, or what the
// daemon suggests for a file.
type completer struct {
	items []view.Option
	// command says that they are commands, which can be sent as they are.
	command    bool
	cursor     int
	start, end int
	suppressed bool
	lastValue  string
	// asked is the last word suggestions were asked for.
	asked string
}

func (c *completer) active() bool { return len(c.items) > 0 }

func (c *completer) close() { c.items, c.cursor = nil, 0 }

// word is where the word before the cursor starts.
func word(value string, cursor int) int {
	cursor = stylepkg.Clamp(cursor, 0, len(value))
	return strings.LastIndexAny(value[:cursor], " \t\r\n") + 1
}

func (a *ui) refreshCompletion() {
	if a.dialog != nil {
		return
	}
	value, c := a.ed.value(), &a.comp
	if value != c.lastValue {
		c.suppressed = false
	}
	c.lastValue = value
	c.close()
	if c.suppressed {
		return
	}
	var composer view.Node
	if nodes := a.scr.Slots[view.Write]; len(nodes) > 0 {
		composer = nodes[0]
	}
	cursor := a.ed.cursorOffset()
	c.start, c.end = word(value, cursor), cursor
	typed := value[c.start:cursor]
	switch {
	case c.start == 0 && strings.HasPrefix(typed, "/"):
		c.command = true
		c.items = composer.Options
		if typed != "/" {
			c.items = view.Filter(typed[1:], composer.Options)
			for i, item := range c.items {
				if item.ID == typed {
					c.items = append([]view.Option{item}, append(append([]view.Option(nil), c.items[:i]...), c.items[i+1:]...)...)
					break
				}
			}
		}
		if len(c.items) == 1 && value == c.items[0].ID {
			c.close()
		}
	case strings.HasPrefix(typed, "@"):
		c.command = false
		query := typed[1:]
		if query == "" {
			return
		}
		for _, child := range composer.Children {
			if child.Kind == view.List && child.Value == query {
				c.items = child.Options
			}
		}
		if c.asked != query {
			c.asked = query
			a.opts.Screen.Do(view.Event{Do: view.Suggest, Value: query})
		}
	}
}

// completerKey handles a key while there is something to pick; done is false
// for one that goes on to the composer.
func (a *ui) completerKey(msg tea.KeyPressMsg) (cmd tea.Cmd, done bool) {
	c, km := &a.comp, editorKeys
	switch {
	case msg.String() == "esc":
		c.close()
		c.suppressed, c.lastValue = true, a.ed.value()
		return nil, true
	case key.Matches(msg, km.CursorUp, km.CursorPrev):
		c.cursor = (c.cursor + len(c.items) - 1) % len(c.items)
		return nil, true
	case key.Matches(msg, km.CursorDown, km.CursorNext):
		c.cursor = (c.cursor + 1) % len(c.items)
		return nil, true
	case key.Matches(msg, km.Accept):
		value, choice := a.ed.value(), c.items[min(c.cursor, len(c.items)-1)].ID
		sends := c.command && key.Matches(msg, km.Submit)
		a.ed.setValueAt(value[:c.start]+choice+value[c.end:], c.start+len(choice))
		c.close()
		if sends {
			return a.send(view.Send), true
		}
		a.refreshCompletion()
		return nil, true
	}
	return nil, false
}

func (a *ui) completerView(level int) string {
	c, st := &a.comp, a.st
	if level >= 2 || !c.active() {
		return ""
	}
	content := a.lay.Content()
	rows := maxCompletions
	if level == 1 {
		rows = 1
	}
	start := stylepkg.Clamp(c.cursor-rows+1, 0, max(len(c.items)-rows, 0))
	shown := c.items[start:min(start+rows, len(c.items))]
	names := 0
	for _, item := range shown {
		names = max(names, lipgloss.Width(item.Label))
	}
	names = min(names, content/2)
	lines := make([]string, 0, len(shown)+1)
	for i, item := range shown {
		name := item.Label + strings.Repeat(" ", max(names-lipgloss.Width(item.Label), 0))
		desc := item.Detail
		if a.lay.Compact && content-names-stylepkg.ColumnGap-2 < minDetailWidth {
			desc = ""
		}
		gap := strings.Repeat(" ", stylepkg.ColumnGap)
		if start+i == c.cursor {
			lines = append(lines, stylepkg.Indent(st.Dialog.Selected.Width(content).Render(stylepkg.Fit(strings.TrimRight("→ "+name+gap+desc, " "), content)), stylepkg.Gutter))
			continue
		}
		lines = append(lines, stylepkg.Indent(stylepkg.Fit("  "+st.Dialog.Text.Render(name)+gap+st.Dialog.Dim.Render(desc), content), stylepkg.Gutter))
	}
	if len(c.items) > rows {
		lines = append(lines, stylepkg.Indent(st.Dialog.Dim.Render(fmt.Sprintf("(%d/%d)", c.cursor+1, len(c.items))), stylepkg.Gutter))
	}
	return strings.Join(lines, "\n")
}
