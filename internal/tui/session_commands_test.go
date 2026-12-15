package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func TestNameCommandPersists(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ := newPersistApp(t, Options{Sessions: store})
	m = runCommand(t, m, "/name First name")
	if m.ui.pendingName != "First name" {
		t.Fatalf("pending name = %q", m.ui.pendingName)
	}
	if !hasCommitted(m, "named the session: First name") {
		t.Fatalf("committed = %v", m.committed)
	}
	m = runCommand(t, m, "hello there")
	if m.journal == nil {
		t.Fatal("the run should open a journal")
	}
	if !hasCommitted(m, "named the session: First name") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.ui.pendingName != "" {
		t.Fatalf("pending name = %q", m.ui.pendingName)
	}
	m = runCommand(t, m, "/name Second name")
	if !hasCommitted(m, "named the session: Second name") {
		t.Fatalf("committed = %v", m.committed)
	}
	path := m.journal.Path()
	log := waitForLog(t, path, func(log settings.SessionLog) bool {
		return log.Header.Title == "Second name"
	})
	if log.Header.Title != "Second name" {
		t.Fatalf("title = %q", log.Header.Title)
	}
	m.ui.closeJournal(true)
	infos, err := store.List(m.opts.Cwd, false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(infos) != 1 || infos[0].Title != "Second name" {
		t.Fatalf("infos = %#v", infos)
	}
}

func TestNameCommandNeedsATitle(t *testing.T) {
	m, _ := newDialogApp(t)
	m = runCommand(t, m, "/name")
	if !hasCommitted(m, "usage: /name <title>") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestSessionInfoShowsNameDriverAndSettings(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ := newPersistApp(t, Options{Sessions: store, AgentDir: t.TempDir()})
	m = runCommand(t, m, "/name Named session")
	m = runCommand(t, m, "/session")
	text := strings.Join(m.committed, "\n")
	for _, want := range []string{"name: Named session", "settings.db"} {
		if !strings.Contains(text, want) {
			t.Fatalf("committed missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "driver:") {
		t.Fatalf("session info still reports a driver:\n%s", text)
	}
}

func TestExportCommandWritesAFile(t *testing.T) {
	m, _ := newDialogApp(t)
	m.committed = []string{"\x1b[31mred\x1b[0m block", "second block"}
	path := filepath.Join(t.TempDir(), "out.md")
	m = runCommand(t, m, "/export "+path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if string(data) != "red block\n\nsecond block" {
		t.Fatalf("export = %q", data)
	}
	if strings.Contains(string(data), "\x1b") {
		t.Fatalf("export kept ANSI escapes: %q", data)
	}
	want := strings.Join(strings.Fields("exported to "+path), "")
	matched := false
	for _, entry := range m.committed {
		if strings.Contains(strings.Join(strings.Fields(stripped(entry)), ""), want) {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestExportDefaultPathRefusesOverwrite(t *testing.T) {
	cwd := t.TempDir()
	store := &settings.SessionStore{Dir: t.TempDir()}
	journal, err := store.Create(cwd, nil, "title")
	if err != nil {
		t.Fatalf("create journal: %v", err)
	}
	t.Cleanup(func() { _ = journal.Close(false) })
	m, _, _ := newPersistApp(t, Options{Sessions: store, Cwd: cwd})
	m.ui.journal = journal
	m.committed = []string{"hello"}
	m = runCommand(t, m, "/export")
	path := filepath.Join(cwd, "endmin-session-"+journal.ID()+".md")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat export: %v", err)
	}
	m = runCommand(t, m, "/export")
	if !hasCommitted(m, "export:") {
		t.Fatalf("committed = %v", m.committed)
	}
	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %v", entries)
	}
}

func TestCopyCommandCopiesTheLastAssistantBlock(t *testing.T) {
	m, _ := newDialogApp(t)
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	m = step(t, m, eventMsg{ev: messageChunk("the answer")})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
	cmd := m.ui.copyCommand()
	if cmd == nil {
		t.Fatal("copy returned no command")
	}
	if !hasCommitted(m, "copied the last assistant message") {
		t.Fatalf("committed = %v", m.committed)
	}
	msg := cmd()
	found := false
	switch value := msg.(type) {
	case tea.BatchMsg:
		for _, sub := range value {
			if sub != nil && fmt.Sprint(sub()) == "the answer" {
				found = true
			}
		}
	default:
		found = fmt.Sprint(value) == "the answer"
	}
	if !found {
		t.Fatalf("clipboard = %#v", msg)
	}
}

func TestCopyCommandCopiesTheHandoffAfterOutputAccepted(t *testing.T) {
	m, _ := newDialogApp(t)
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	m = step(t, m, eventMsg{ev: outputAccepted("# Findings\n\nthe handoff body")})
	if !hasCommitted(m, "research") {
		t.Fatalf("committed = %v", m.committed)
	}
	if !strings.Contains(m.ui.lastAssistant, "the handoff body") {
		t.Fatalf("last assistant = %q", m.ui.lastAssistant)
	}
	cmd := m.ui.copyCommand()
	if cmd == nil {
		t.Fatal("copy returned no command")
	}
	if !hasCommitted(m, "copied the last assistant message") {
		t.Fatalf("committed = %v", m.committed)
	}
	found := false
	for _, msg := range execCmds(cmd) {
		if strings.Contains(fmt.Sprint(msg), "the handoff body") {
			found = true
		}
	}
	if !found {
		t.Fatalf("clipboard = %v, want the handoff markdown", m.committed)
	}
}

func TestCopyCommandWithoutAssistantText(t *testing.T) {
	m, _ := newDialogApp(t)
	m = runCommand(t, m, "/copy")
	if !hasCommitted(m, "no assistant message to copy") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.ui.lastAssistant != "" {
		t.Fatalf("last assistant = %q", m.ui.lastAssistant)
	}
}
