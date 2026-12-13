package tui

import (
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type frameLayout struct {
	width   int
	height  int
	frame   int
	printed int
}

func visualRows(text string, width int) int {
	if width < 1 {
		width = 1
	}
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		cells := ansi.StringWidth(line)
		lineRows := (cells + width - 1) / width
		if lineRows < 1 {
			lineRows = 1
		}
		rows += lineRows
	}
	return rows
}

func (l *frameLayout) fit(contentRows int) {
	if contentRows < 0 {
		contentRows = 0
	}
	if contentRows > l.height {
		contentRows = l.height
	}
	if contentRows > l.frame {
		l.frame = contentRows
	}
	if l.frame > l.height {
		l.frame = l.height
	}
}

func (l *frameLayout) consume(rows, contentRows int) {
	if rows < 0 {
		rows = 0
	}
	l.printed += rows
	l.frame -= rows
	if l.frame < contentRows {
		l.frame = contentRows
	}
	if l.frame < 0 {
		l.frame = 0
	}
	if l.frame > l.height {
		l.frame = l.height
	}
}

func (l *frameLayout) pad(content string) string {
	rows := visualRows(content, l.width)
	padding := l.frame - rows
	if padding < 0 {
		padding = 0
	}
	return strings.Repeat("\n", padding) + content
}

func (l *frameLayout) resize(height int) {
	if height < 0 {
		height = 0
	}
	previous := l.height
	l.height = height
	if l.frame == 0 {
		l.frame = height
		return
	}
	if height > previous && l.printed < height {
		l.frame = height - l.printed
	}
	if l.frame > height {
		l.frame = height
	}
	if l.frame < 0 {
		l.frame = 0
	}
}

func (a *app) header() string {
	lines := []string{
		a.st.accent.Render("endmin " + a.headerVersion()),
		a.st.dim.Render("esc interrupt · ctrl+c clear/exit · / commands · @ files · ctrl+l model · shift+tab effort · ctrl+o tools"),
	}
	if a.opts.Config != nil {
		driver := a.settingValue("driver")
		if driver == "" {
			driver = "default"
		}
		line := "driver " + driver
		if a.opts.AgentDir != "" {
			line += " · settings " + filepath.Join(a.opts.AgentDir, "settings.db")
		}
		lines = append(lines, a.st.dim.Render(line))
	}
	return strings.Join(lines, "\n")
}

func (a *app) headerVersion() string {
	if a.opts.Version == "" {
		return "dev"
	}
	return a.opts.Version
}

func (a *app) printed(text string) tea.Cmd {
	a.layout.consume(visualRows(text, a.width), a.contentRows())
	return tea.Println(text)
}

func (a *app) contentRows() int {
	return visualRows(a.content(), a.width)
}
