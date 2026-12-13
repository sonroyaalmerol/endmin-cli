package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"
)

var _ Config = (*fakeConfig)(nil)
var _ Config = (*configops.Service)(nil)

func newDialogApp(t *testing.T) (Model, *fakeConfig) {
	t.Helper()
	cfg := newFakeConfig()
	m := New(t.Context(), Options{
		Cwd:    "/home/tester/project",
		Home:   "/home/tester",
		Config: cfg,
	})
	m.listenHook = nil
	m.ed.focus()
	return m, cfg
}

func TestDialogChooseAskChain(t *testing.T) {
	m, cfg := newDialogApp(t)
	var got []string
	m.app.choose("Pick", selectorItemsFromStrings([]string{"alpha", "beta"}), false, func(item selectorItem) tea.Cmd {
		m.app.ask("Value", false, "", func(value string) tea.Cmd {
			got = append(got, item.ID+"="+value)
			return nil
		})
		return nil
	})
	m = step(t, m, enterKey())
	if askTop(m) == nil {
		t.Fatal("expected an ask prompt")
	}
	m.ed.setValue("typed")
	m = step(t, m, enterKey())
	if len(got) != 1 || got[0] != "alpha=typed" {
		t.Fatalf("got = %v", got)
	}
	if m.app.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.app.overlay.Len())
	}
	if calls := cfg.callsMade(); len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestDialogEscRestoresDraft(t *testing.T) {
	m, cfg := newDialogApp(t)
	picked := false
	m.app.choose("Pick", selectorItemsFromStrings([]string{"alpha"}), false, func(selectorItem) tea.Cmd {
		picked = true
		return nil
	})
	m = step(t, m, escKey())
	if picked {
		t.Fatal("esc should not pick")
	}
	if m.app.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.app.overlay.Len())
	}
	m.ed.setValue("keep me")
	submitted := false
	m.app.ask("Secret", true, "", func(string) tea.Cmd {
		submitted = true
		return nil
	})
	m = step(t, m, typeKey('x', "x"))
	m = step(t, m, escKey())
	if submitted {
		t.Fatal("esc should not submit")
	}
	if m.ed.value() != "keep me" {
		t.Fatalf("editor = %q, want the draft", m.ed.value())
	}
	if m.ed.mask {
		t.Fatal("mask should be cleared")
	}
	if m.app.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.app.overlay.Len())
	}
	if calls := cfg.callsMade(); len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestAskMaskRendersBullets(t *testing.T) {
	m, _ := newDialogApp(t)
	m.app.ask("Token", true, "hunter2", func(string) tea.Cmd { return nil })
	view := stripped(m.view())
	if !strings.Contains(view, "•••••••") {
		t.Fatalf("view missing the mask:\n%s", view)
	}
	if strings.Contains(view, "hunter2") {
		t.Fatalf("view leaked the secret:\n%s", view)
	}
	if !strings.Contains(view, "Token") {
		t.Fatalf("view missing the prompt:\n%s", view)
	}
}

func TestDialogWaitsForPendingPrompt(t *testing.T) {
	m, _ := newDialogApp(t)
	sel := dialog.NewSelector(&m.app.st, permissionID+"perm-1", "Permission", selectorItemsFromStrings([]string{"allow"}), false)
	m.app.overlay.Push(sel)
	m.app.choose("Settings", selectorItemsFromStrings([]string{"driver"}), false, func(selectorItem) tea.Cmd {
		return nil
	})
	if m.app.overlay.Top() != sel || m.app.overlay.Len() != 1 {
		t.Fatalf("dialogs = %d", m.app.overlay.Len())
	}
	if !strings.Contains(stripped(m.view()), "finish the pending prompt first") {
		t.Fatalf("view = %q", stripped(m.view()))
	}
}

func TestConfigResultMsgPostsNotice(t *testing.T) {
	m, _ := newDialogApp(t)
	ran := false
	m = step(t, m, configResultMsg{level: "info", text: "saved key=value", next: func() tea.Cmd {
		ran = true
		return nil
	}})
	if !ran {
		t.Fatal("expected the continuation to run")
	}
	if !strings.Contains(strings.Join(m.committed, "\n"), "saved key=value") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestAskNeverEntersHistory(t *testing.T) {
	m, _ := newDialogApp(t)
	m.app.ask("Secret", true, "hunter2", func(string) tea.Cmd { return nil })
	m = step(t, m, enterKey())
	if len(m.ed.history) != 0 {
		t.Fatalf("history = %v", m.ed.history)
	}
	if len(m.committed) != 0 {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestAskSecretKillBufferCleared(t *testing.T) {
	m, _ := newDialogApp(t)
	m.ed.setValue("draft")
	m.app.ask("Secret", true, "", func(string) tea.Cmd { return nil })
	m = step(t, m, typeKey('h', "h"))
	m.ed.setValue("hunter2")
	m = step(t, m, ctrlKey('u'))
	if m.ed.kill != "" {
		t.Fatalf("kill = %q after killing a secret", m.ed.kill)
	}
	m = step(t, m, escKey())
	if m.ed.kill != "" {
		t.Fatalf("kill = %q after cancelling an ask", m.ed.kill)
	}
}

func TestKeepDialogStaysOpen(t *testing.T) {
	m, _ := newDialogApp(t)
	picks := 0
	m.app.chooseKeep("Pick", selectorItemsFromStrings([]string{"alpha", "beta"}), false, func(item selectorItem) tea.Cmd {
		picks++
		m.app.topSelector().SetItemsKeep([]selectorItem{{ID: item.ID, Label: item.ID + "!"}})
		return nil
	})
	m = step(t, m, enterKey())
	if picks != 1 {
		t.Fatalf("picks = %d", picks)
	}
	sel := m.app.topSelector()
	if sel == nil {
		t.Fatal("expected the selector to stay open")
	}
	if item, _ := sel.Selected(); item.ID != "alpha" || item.Label != "alpha!" {
		t.Fatalf("selected = %#v", item)
	}
}

func TestNonKeepDialogCloses(t *testing.T) {
	m, _ := newDialogApp(t)
	m.app.choose("Pick", selectorItemsFromStrings([]string{"alpha"}), false, func(selectorItem) tea.Cmd {
		return nil
	})
	m = step(t, m, enterKey())
	if m.app.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.app.overlay.Len())
	}
}
