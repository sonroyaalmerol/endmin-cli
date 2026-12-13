package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const maxCompletions = 10

type completionKind int

const (
	completionNone completionKind = iota
	completionSlash
	completionFile
)

type completer struct {
	commands []string
	files    []string
	kind     completionKind
	items    []string
	cursor   int
	start    int
	end      int
}

func newCompleter(commands []string) *completer {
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

func (c *completer) update(value string, cursor int) bool {
	c.close()
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(value) {
		cursor = len(value)
	}
	if strings.HasPrefix(value, "/") {
		if cursor < 1 || strings.ContainsAny(value, " \n\t") {
			return false
		}
		query := value[1:cursor]
		items := append([]string(nil), c.commands...)
		if query != "" {
			items = rankMatches(query, c.commands, 0)
		}
		if len(items) == 0 {
			return false
		}
		c.kind = completionSlash
		c.items = items
		c.start = 0
		c.end = cursor
		return true
	}
	start := cursor
	for start > 0 && !isTokenSpace(value[start-1]) {
		start--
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
	c.items = items
	c.start = start
	c.end = cursor
	return true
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
	choice := c.items[c.cursor]
	updated := value[:c.start] + choice + value[c.end:]
	position := c.start + len(choice)
	c.close()
	return updated, position, true
}

func (c *completer) view(width int, st styles) string {
	if !c.active() {
		return ""
	}
	if width <= 0 {
		width = 80
	}
	start := 0
	if c.cursor >= maxCompletions {
		start = c.cursor - maxCompletions + 1
	}
	if start > len(c.items)-maxCompletions {
		start = max(len(c.items)-maxCompletions, 0)
	}
	end := min(start+maxCompletions, len(c.items))
	lines := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		item := c.items[i]
		if i == c.cursor {
			lines = append(lines, st.selected.Width(width).Render("> "+item))
			continue
		}
		lines = append(lines, st.muted.Render("  "+item))
	}
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

func (c *completer) handle(msg tea.KeyPressMsg) (accepted bool, closed bool) {
	if !c.active() {
		return false, false
	}
	switch msg.String() {
	case "up", "ctrl+p":
		c.move(-1)
		return false, false
	case "down", "ctrl+n":
		c.move(1)
		return false, false
	case "tab", "enter":
		return true, false
	case "esc":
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
