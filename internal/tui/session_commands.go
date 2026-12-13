package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
)

const nameUsage = "usage: /name <title>"

func (a *app) nameCommand(arg string) tea.Cmd {
	title := strings.TrimSpace(arg)
	if title == "" {
		a.notice("warning", nameUsage)
		return a.commitCmd()
	}
	if a.journal == nil {
		a.pendingName = title
		a.sessionName = title
		a.notice("info", "named the session: "+title)
		return a.commitCmd()
	}
	a.journalFailed(a.journal.SetName(title))
	a.sessionName = title
	a.notice("info", "named the session: "+title)
	return a.commitCmd()
}

func (a *app) exportCommand(arg string) tea.Cmd {
	path := strings.TrimSpace(arg)
	defaultPath := path == ""
	if defaultPath {
		path = filepath.Join(a.opts.Cwd, "endmin-session-"+a.exportID()+".md")
	}
	text := ansi.Strip(strings.Join(a.committed, "\n\n"))
	if defaultPath {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			a.notice("error", "export: "+err.Error())
			return a.commitCmd()
		}
		_, writeErr := file.WriteString(text)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			a.notice("error", "export: "+err.Error())
			return a.commitCmd()
		}
	} else if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		a.notice("error", "export: "+err.Error())
		return a.commitCmd()
	}
	a.notice("info", "exported to "+path)
	return a.commitCmd()
}

func (a *app) exportID() string {
	if a.journal != nil && a.journal.ID() != "" {
		return a.journal.ID()
	}
	return time.Now().Format("20060102-150405")
}

func (a *app) copyCommand() tea.Cmd {
	text := a.lastAssistant
	if strings.TrimSpace(text) == "" {
		text = lastAssistantText(a.tr.Items())
	}
	if strings.TrimSpace(text) == "" {
		a.notice("warning", "no assistant message to copy")
		return a.commitCmd()
	}
	a.notice("info", "copied the last assistant message")
	return tea.Batch(tea.SetClipboard(text), a.commitCmd())
}

func lastAssistantText(items []list.Item) string {
	text := ""
	for _, item := range items {
		if itemKind(item) != kindAssistant {
			continue
		}
		if value := itemText(item); strings.TrimSpace(value) != "" {
			text = value
		}
	}
	return text
}
