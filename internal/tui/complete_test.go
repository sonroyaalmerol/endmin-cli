package tui

import (
	"slices"
	"strings"
	"testing"
)

func TestCompleterSlashCommands(t *testing.T) {
	c := newCompleter(commandList())
	if !c.update("/mo", len("/mo")) {
		t.Fatal("expected slash completion")
	}
	if len(c.items) == 0 || c.items[0] != "/model" {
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
	if len(c.items) == 0 || c.items[0] != "/model" {
		t.Fatalf("items = %v, want the local commands first", c.items)
	}
	for _, want := range []string{"/model", "/workflow", "/workflow-pause"} {
		if !slices.Contains(c.items, want) {
			t.Fatalf("items missing %q: %v", want, c.items)
		}
	}
	rows := strings.Count(c.view(40, newStyles()), "\n") + 1
	if rows > maxCompletions {
		t.Fatalf("view has %d rows, want at most %d", rows, maxCompletions)
	}
}

func TestCompleterSlashStopsAtSpace(t *testing.T) {
	c := newCompleter(commandList())
	if c.update("/model fast", len("/model fast")) {
		t.Fatal("slash completion should not run after a space")
	}
	if c.update("hello /mo", len("hello /mo")) {
		t.Fatal("slash completion should only run at the start of the buffer")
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
	view := stripped(c.view(40, newStyles()))
	if !strings.Contains(view, "> /model") {
		t.Fatalf("view = %q", view)
	}
	if c.view(40, newStyles()) == "" {
		t.Fatal("expected a view when active")
	}
	c.close()
	if c.view(40, newStyles()) != "" {
		t.Fatal("expected an empty view when closed")
	}
}
