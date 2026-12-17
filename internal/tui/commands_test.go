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

const (
	teaKeyTab = tea.KeyTab
	teaKeyEsc = tea.KeyEscape
)

func TestLocalCommand(t *testing.T) {
	cases := []struct {
		text string
		name string
		arg  string
		ok   bool
	}{
		{"/model fast", "/model", "fast", true},
		{"/quit", "/quit", "", true},
		{"/metrics", "/metrics", "", true},
		{"/workflow", "", "", false},
		{"hello", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range cases {
		name, arg, ok := localCommand(tc.text)
		if name != tc.name || arg != tc.arg || ok != tc.ok {
			t.Fatalf("localCommand(%q) = %q %q %v", tc.text, name, arg, ok)
		}
	}
}

func TestNameCommandPersists(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ := newPersistApp(t, Options{Sessions: LocalSessions(store)})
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
	m, _, _ := newPersistApp(t, Options{Sessions: LocalSessions(store), AgentDir: t.TempDir()})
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
	m.committed = []string{"red block", "second block"}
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
	m, _, _ := newPersistApp(t, Options{Sessions: LocalSessions(store), Cwd: cwd})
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

func TestCompleterFiles(t *testing.T) {
	c := newCompleter(commandList())
	c.setFiles([]string{"internal/parser/file.go", "internal/path/runner.go", "README.md"})
	value := "see @par"
	if !c.update(value, len(value)) {
		t.Fatal("expected file completion")
	}
	if len(c.items) != 2 {
		t.Fatalf("items = %v", c.items)
	}
	updated, pos, ok := c.accept(value)
	if !ok {
		t.Fatal("expected accept")
	}
	if updated != "see internal/parser/file.go" {
		t.Fatalf("updated = %q", updated)
	}
	if pos != len(updated) {
		t.Fatalf("pos = %d, want %d", pos, len(updated))
	}
}

func TestCompleterFileLimit(t *testing.T) {
	files := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		files = append(files, "file-"+string(rune('a'+i))+".go")
	}
	c := newCompleter(commandList())
	c.setFiles(files)
	if !c.update("@", 1) {
		t.Fatal("expected completion for a bare @")
	}
	if len(c.items) != maxCompletions {
		t.Fatalf("items = %d, want %d", len(c.items), maxCompletions)
	}
}

func TestCompleterKeys(t *testing.T) {
	c := newCompleter(commandList())
	c.setFiles([]string{"alpha.go", "beta.go"})
	c.update("@", 1)
	accepted, closed := c.handle(typeKey('x', "x"))
	if accepted || closed {
		t.Fatalf("typing should not accept: %v %v", accepted, closed)
	}
	accepted, _ = c.handle(pressKey(9))
	if !accepted {
		t.Fatal("tab should accept")
	}
	if _, _, ok := c.accept("@"); !ok {
		t.Fatal("expected accept to apply")
	}
	accepted, _ = c.handle(pressKey(teaKeyTab))
	if accepted {
		t.Fatal("unexpected accept after close")
	}
	c.update("@", 1)
	_, closed = c.handle(pressKey(teaKeyEsc))
	if !closed || c.active() {
		t.Fatalf("esc should close: %v", closed)
	}
}

func TestCompleterView(t *testing.T) {
	c := newCompleter(commandList())
	c.update("/mo", len("/mo"))
	view := stripped(completerView(c, 40))
	if !strings.Contains(view, "→ /model") {
		t.Fatalf("view = %q", view)
	}
	if !strings.Contains(view, "choose the model") {
		t.Fatalf("view = %q", view)
	}
	if completerView(c, 40) == "" {
		t.Fatal("expected a view when active")
	}
	c.close()
	if completerView(c, 40) != "" {
		t.Fatal("expected an empty view when closed")
	}
}
