package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

const maxCompletions = 5

type completionKind int

const (
	completionNone completionKind = iota
	completionSlash
	completionFile
)

type compItem struct {
	name string
	desc string
}

type completer struct {
	commands   []compItem
	files      []string
	kind       completionKind
	items      []compItem
	cursor     int
	start      int
	end        int
	suppressed bool
	lastValue  string
}

func newCompleter(commands []compItem) *completer {
	return &completer{commands: commands}
}

func (c *completer) setFiles(files []string) {
	c.files = files
}

func (c *completer) active() bool {
	return c.kind != completionNone && len(c.items) > 0
}

func (c *completer) close() {
	c.kind = completionNone
	c.items = nil
	c.cursor = 0
	c.start = 0
	c.end = 0
}

func (c *completer) suppress(value string) {
	c.close()
	c.suppressed = true
	c.lastValue = value
}

func (c *completer) selected() (compItem, bool) {
	if c.cursor < 0 || c.cursor >= len(c.items) {
		return compItem{}, false
	}
	return c.items[c.cursor], true
}

func (c *completer) update(value string, cursor int) bool {
	c.close()
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(value) {
		cursor = len(value)
	}
	start := cursor
	for start > 0 && !isTokenSpace(value[start-1]) {
		start--
	}
	if start == 0 && start < cursor && value[start] == '/' && !strings.ContainsAny(value[start:cursor], " \n\t") {
		query := value[start+1 : cursor]
		items := append([]compItem(nil), c.commands...)
		if query != "" {
			items = rankCommandItems(query, c.commands)
		}
		if len(items) == 0 {
			return false
		}
		c.kind = completionSlash
		c.items = items
		c.start = start
		c.end = cursor
		return true
	}
	if start >= len(value) || value[start] != '@' || cursor <= start {
		return false
	}
	query := value[start+1 : cursor]
	if strings.ContainsAny(query, "\n\t") {
		return false
	}
	items := rankMatches(query, c.files, maxCompletions)
	if len(items) == 0 {
		return false
	}
	c.kind = completionFile
	c.items = make([]compItem, 0, len(items))
	for _, name := range items {
		c.items = append(c.items, compItem{name: name})
	}
	c.start = start
	c.end = cursor
	return true
}

func rankCommandItems(query string, commands []compItem) []compItem {
	names := make([]string, 0, len(commands))
	for _, command := range commands {
		names = append(names, command.name)
	}
	matched := rankMatches(query, names, 0)
	exact := "/" + query
	ordered := make([]string, 0, len(matched))
	for _, name := range matched {
		if name == exact {
			ordered = append(ordered, name)
		}
	}
	for _, name := range matched {
		if name != exact {
			ordered = append(ordered, name)
		}
	}
	out := make([]compItem, 0, len(ordered))
	for _, name := range ordered {
		for _, command := range commands {
			if command.name == name {
				out = append(out, command)
				break
			}
		}
	}
	return out
}

func (c *completer) move(delta int) {
	count := len(c.items)
	if count == 0 {
		c.cursor = 0
		return
	}
	c.cursor = (c.cursor + delta) % count
	if c.cursor < 0 {
		c.cursor += count
	}
}

func (c *completer) accept(value string) (string, int, bool) {
	if !c.active() || c.cursor < 0 || c.cursor >= len(c.items) {
		return value, 0, false
	}
	if c.start < 0 || c.end > len(value) || c.start > c.end {
		return value, 0, false
	}
	choice := c.items[c.cursor].name
	updated := value[:c.start] + choice + value[c.end:]
	position := c.start + len(choice)
	c.close()
	return updated, position, true
}

func (c *completer) view(width int, st styles.Styles) string {
	if !c.active() {
		return ""
	}
	width = common.WidthOr(width)
	start := 0
	if c.cursor >= maxCompletions {
		start = c.cursor - maxCompletions + 1
	}
	if start > len(c.items)-maxCompletions {
		start = max(len(c.items)-maxCompletions, 0)
	}
	end := min(start+maxCompletions, len(c.items))
	nameWidth := 0
	for i := start; i < end; i++ {
		nameWidth = max(nameWidth, lipgloss.Width(c.items[i].name))
	}
	if nameWidth > width/2 {
		nameWidth = width / 2
	}
	lines := make([]string, 0, end-start+1)
	for i := start; i < end; i++ {
		item := c.items[i]
		name := item.name
		if pad := nameWidth - lipgloss.Width(name); pad > 0 {
			name += strings.Repeat(" ", pad)
		}
		if i == c.cursor {
			row := "→ " + name
			if item.desc != "" {
				row += "  " + item.desc
			}
			lines = append(lines, st.Dialog.Selected.Width(width).Render(row))
			continue
		}
		row := "  " + st.Dialog.Text.Render(name)
		if item.desc != "" {
			row += "  " + st.Dialog.Dim.Render(item.desc)
		}
		lines = append(lines, row)
	}
	if len(c.items) > maxCompletions {
		lines = append(lines, st.Dialog.Dim.Render(fmt.Sprintf("(%d/%d)", c.cursor+1, len(c.items))))
	}
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

func (c *completer) handle(msg tea.KeyPressMsg) (accepted bool, closed bool) {
	if !c.active() {
		return false, false
	}
	km := DefaultKeyMap().Completer
	switch {
	case key.Matches(msg, km.Prev):
		c.move(-1)
		return false, false
	case key.Matches(msg, km.Next):
		c.move(1)
		return false, false
	case key.Matches(msg, km.Accept):
		return true, false
	case key.Matches(msg, km.Dismiss):
		c.close()
		return false, true
	}
	return false, false
}

func isTokenSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r':
		return true
	}
	return false
}
