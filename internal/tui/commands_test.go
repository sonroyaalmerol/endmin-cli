package tui

import (
	tea "charm.land/bubbletea/v2"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	teaKeyTab = tea.KeyTab
	teaKeyEsc = tea.KeyEscape
)

func TestCommandList(t *testing.T) {
	commands := commandNames(commandList())
	if !slices.Contains(commands, "/model") || !slices.Contains(commands, "/quit") {
		t.Fatalf("missing local commands: %v", commands)
	}
	for _, command := range core.Commands() {
		if !slices.Contains(commands, "/"+command) {
			t.Fatalf("missing workflow command %q", "/"+command)
		}
	}
}

func TestLocalCommand(t *testing.T) {
	cases := []struct {
		text string
		name string
		arg  string
		ok   bool
	}{
		{"/model fast", "/model", "fast", true},
		{"/quit", "/quit", "", true},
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

func TestWorkflowCommand(t *testing.T) {
	if name, ok := workflowCommand("/workflow-next"); !ok || name != "/workflow-next" {
		t.Fatalf("workflowCommand = %q %v", name, ok)
	}
	if _, ok := workflowCommand("/model"); ok {
		t.Fatal("/model is a local command")
	}
	if _, ok := workflowCommand("workflow-next"); ok {
		t.Fatal("workflow commands need the leading slash")
	}
}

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

func TestCompleterSlashCommands(t *testing.T) {
	c := newCompleter(commandList())
	if !c.update("/mo", len("/mo")) {
		t.Fatal("expected slash completion")
	}
	if len(c.items) == 0 || c.items[0].name != "/model" {
		t.Fatalf("items = %v", c.items)
	}
	value, pos, ok := c.accept("/mo")
	if !ok || value != "/model" || pos != len("/model") {
		t.Fatalf("accept = %q %d %v", value, pos, ok)
	}
	if c.active() {
		t.Fatal("completion should close after accepting")
	}
}

func TestCompleterSlashListsAllCommands(t *testing.T) {
	c := newCompleter(commandList())
	if !c.update("/", 1) {
		t.Fatal("expected slash completion")
	}
	if len(c.items) == 0 || c.items[0].name != "/model" {
		t.Fatalf("items = %v, want the local commands first", c.items)
	}
	for _, want := range []string{"/model", "/workflow", "/workflow-pause"} {
		if !slices.Contains(commandNames(c.items), want) {
			t.Fatalf("items missing %q: %v", want, c.items)
		}
	}
	rows := strings.Count(completerView(c, 40), "\n") + 1
	if rows > maxCompletions+1 {
		t.Fatalf("view has %d rows, want at most %d", rows, maxCompletions+1)
	}
}

func TestCompleterSlashStopsAtSpace(t *testing.T) {
	c := newCompleter(commandList())
	if c.update("/model fast", len("/model fast")) {
		t.Fatal("slash completion should not run for a non-command token")
	}
	if c.update("hello /mo", len("hello /mo")) {
		t.Fatal("slash completion should not run for a slash token in the buffer")
	}
}

func TestCompleterSlashRequiresStart(t *testing.T) {
	c := newCompleter(commandList())
	if c.update("see /usr/bin", len("see /usr/bin")) {
		t.Fatal("slash completion should not run mid-text")
	}
	if c.update(" /mo", len(" /mo")) {
		t.Fatal("slash completion should not run after a leading space")
	}
	if !c.update("/mo", len("/mo")) {
		t.Fatal("slash completion should run at offset 0")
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

func TestCompleterFilesMidBuffer(t *testing.T) {
	c := newCompleter(commandList())
	c.setFiles([]string{"internal/parser/file.go"})
	value := "see @par and more"
	if !c.update(value, len("see @par")) {
		t.Fatal("expected file completion at the cursor")
	}
	updated, _, ok := c.accept(value)
	if !ok {
		t.Fatal("expected accept")
	}
	if updated != "see internal/parser/file.go and more" {
		t.Fatalf("updated = %q", updated)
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
	c.update("/m", len("/m"))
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

func commandNames(items []compItem) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.name)
	}
	return names
}

func TestCompleterExactMatchFirst(t *testing.T) {
	c := newCompleter(commandList())
	if !c.update("/model", len("/model")) {
		t.Fatal("expected slash completion")
	}
	if c.items[0].name != "/model" {
		t.Fatalf("items = %v", commandNames(c.items))
	}
}

func TestCompleterSuppressDoesNotReopen(t *testing.T) {
	c := newCompleter(commandList())
	c.suppress("/mo")
	if c.active() {
		t.Fatal("suppress should close the completion")
	}
	c.update("/mo", len("/mo"))
	if !c.active() {
		t.Fatal("a direct update should still complete")
	}
}

func TestCompleterCount(t *testing.T) {
	c := newCompleter(commandList())
	c.update("/", 1)
	view := stripped(completerView(c, 80))
	if !strings.Contains(view, "(1/") {
		t.Fatalf("view = %q", view)
	}
}
