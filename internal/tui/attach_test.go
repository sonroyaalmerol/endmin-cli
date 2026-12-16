package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func putFile(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOnlyAListOfFullPathsIsADrop(t *testing.T) {
	dir := t.TempDir()
	spaced := putFile(t, filepath.Join(dir, "my notes.txt"), "x")
	plain := putFile(t, filepath.Join(dir, "b.pdf"), "x")
	link := func(path string) string {
		path = strings.ReplaceAll(filepath.ToSlash(path), " ", "%20")
		return "file://" + strings.Repeat("/", 1-strings.Count(path[:1], "/")) + path
	}
	pastes := []string{`"` + spaced + `" ` + plain, link(spaced) + "\n" + link(plain)}
	if runtime.GOOS != "windows" { // where a backslash separates, not escapes
		pastes = append(pastes, "'"+spaced+"' "+plain, strings.ReplaceAll(spaced, " ", `\ `)+"\n"+plain)
	}
	for _, paste := range pastes {
		if got := pastedPaths(paste); len(got) != 2 || got[0] != spaced || got[1] != plain {
			t.Errorf("pastedPaths(%q) = %q", paste, got)
		}
	}
	if got := pastedPaths(spaced + "\n"); len(got) != 1 || got[0] != spaced {
		t.Errorf("a path with a bare space = %q", got)
	}
	t.Chdir(dir)
	for _, paste := range []string{"fix " + plain, plain + " is broken", "b.pdf", "/", "", "/login", dir + "/missing", "a\nb"} {
		if got := pastedPaths(paste); got != nil {
			t.Errorf("%q was taken for files: %q", paste, got)
		}
	}
}

func TestADroppedFileIsSentAsAReference(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m = step(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})
	report := putFile(t, filepath.Join(t.TempDir(), "report [v2].pdf"), strings.Repeat("x", 3000))
	m.ed.setValue("summarize ")
	m = step(t, m, tea.PasteMsg{Content: "'" + report + "' "})
	if got := m.ed.value(); got != "summarize [File #1: report (v2).pdf]" {
		t.Fatalf("input = %q", got)
	}
	if view := stripped(m.ui.view()); !strings.Contains(view, filepath.Base(report)+", 2 KB · sent as a reference") {
		t.Fatalf("the input does not say what was dropped:\n%s", view)
	}
	m = step(t, m, enterKey())
	sent := backend.startCalls[0]
	if len(sent.Files) != 1 || sent.Files[0].Path != report || sent.Files[0].Label != "[File #1: report (v2).pdf]" || strings.Contains(sent.Text, "xxx") {
		t.Fatalf("sent %+v", sent)
	}
	if view := strings.Join(strings.Fields(stripped(m.ui.view())), ""); !strings.Contains(view, "[file1:"+strings.ReplaceAll(report, " ", "")) {
		t.Fatalf("the transcript does not name the file:\n%s", view)
	}
}

func TestALongPasteBecomesAReference(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m = step(t, m, tea.WindowSizeMsg{Width: 140, Height: 30})
	long := "panic: runtime error\n" + strings.Repeat("goroutine 1 [running]\n", 300)
	short := "two\nlines"
	m = step(t, m, tea.PasteMsg{Content: short})
	if got := m.ed.value(); got != short {
		t.Fatalf("a short paste = %q", got)
	}
	m.ed.setValue("why? ")
	m = step(t, m, tea.PasteMsg{Content: long})
	if got := m.ed.value(); got != "why? [Pasted text #1: 301 lines]" {
		t.Fatalf("input = %q", got)
	}
	if view := stripped(m.ui.view()); !strings.Contains(view, "starts “panic: runtime error goroutine 1") || !strings.Contains(view, "paste again for the text itself") {
		t.Fatalf("the input does not say what was pasted:\n%s", view)
	}

	// Pasted again, the text itself goes in.
	m = step(t, m, tea.PasteMsg{Content: long})
	if got := m.ed.value(); got != "why? "+long || len(m.ui.attachments) != 0 {
		t.Fatalf("pasting again gave %d bytes and %d attachments", len(got), len(m.ui.attachments))
	}

	// Backspace takes the marker out whole, and nothing is sent for it.
	m.ed.setValue("why? ")
	m = step(t, m, tea.PasteMsg{Content: long})
	m = step(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := m.ed.value(); got != "why? " || len(m.ui.attachments) != 0 {
		t.Fatalf("after backspace %q, %d attachments", got, len(m.ui.attachments))
	}
	m = step(t, m, tea.PasteMsg{Content: long})
	typed := m.ed.value()
	m = step(t, m, enterKey())
	sent := backend.startCalls[0]
	if sent.Text != typed || len(sent.Files) != 1 || sent.Files[0].Content != long || sent.Files[0].Path != "" {
		t.Fatalf("sent %d files with %q", len(sent.Files), sent.Text)
	}
	// The same message from the history still has what it refers to.
	if again := attached(m.ui.takeAttachments(typed)); len(again.Files) != 1 || again.Files[0].Content != long {
		t.Fatalf("sent again: %+v", again)
	}
}

func TestAMaskedSecretIsNeverAttached(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.queueUI(uiRequestData{RequestID: "s", Kind: "secret", Title: "Key"})
	m = step(t, m, tea.PasteMsg{Content: strings.Repeat("k", longPasteBytes+1)})
	if len(m.ui.attachments) != 0 || len(m.ed.value()) != longPasteBytes+1 {
		t.Fatalf("%d attachments, %d bytes typed", len(m.ui.attachments), len(m.ed.value()))
	}
}
