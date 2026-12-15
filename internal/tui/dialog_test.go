package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"
)

var _ Config = (*fakeConfig)(nil)
var _ Config = (*settings.ConfigService)(nil)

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
	m.ui.choose("Pick", selectorItemsFromStrings([]string{"alpha", "beta"}), false, func(item selectorItem) tea.Cmd {
		m.ui.ask("Value", false, "", func(value string) tea.Cmd {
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
	if m.ui.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
	if calls := cfg.callsMade(); len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestDialogEscRestoresDraft(t *testing.T) {
	m, cfg := newDialogApp(t)
	picked := false
	m.ui.choose("Pick", selectorItemsFromStrings([]string{"alpha"}), false, func(selectorItem) tea.Cmd {
		picked = true
		return nil
	})
	m = step(t, m, escKey())
	if picked {
		t.Fatal("esc should not pick")
	}
	if m.ui.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
	m.ed.setValue("keep me")
	submitted := false
	m.ui.ask("Secret", true, "", func(string) tea.Cmd {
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
	if m.ui.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
	if calls := cfg.callsMade(); len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestAskMaskRendersBullets(t *testing.T) {
	m, _ := newDialogApp(t)
	m.ui.ask("Token", true, "hunter2", func(string) tea.Cmd { return nil })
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
	sel := dialog.NewSelector(&m.ui.st, permissionID+"perm-1", "Permission", selectorItemsFromStrings([]string{"allow"}), false)
	m.ui.overlay.Push(sel)
	m.ui.choose("Settings", selectorItemsFromStrings([]string{"driver"}), false, func(selectorItem) tea.Cmd {
		return nil
	})
	if m.ui.overlay.Top() != sel || m.ui.overlay.Len() != 1 {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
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
	m.ui.ask("Secret", true, "hunter2", func(string) tea.Cmd { return nil })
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
	m.ui.ask("Secret", true, "", func(string) tea.Cmd { return nil })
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
	m.ui.chooseKeep("Pick", selectorItemsFromStrings([]string{"alpha", "beta"}), false, func(item selectorItem) tea.Cmd {
		picks++
		m.ui.topSelector().SetItemsKeep([]selectorItem{{ID: item.ID, Label: item.ID + "!"}})
		return nil
	})
	m = step(t, m, enterKey())
	if picks != 1 {
		t.Fatalf("picks = %d", picks)
	}
	sel := m.ui.topSelector()
	if sel == nil {
		t.Fatal("expected the selector to stay open")
	}
	if item, _ := sel.Selected(); item.ID != "alpha" || item.Label != "alpha!" {
		t.Fatalf("selected = %#v", item)
	}
}

func TestNonKeepDialogCloses(t *testing.T) {
	m, _ := newDialogApp(t)
	m.ui.choose("Pick", selectorItemsFromStrings([]string{"alpha"}), false, func(selectorItem) tea.Cmd {
		return nil
	})
	m = step(t, m, enterKey())
	if m.ui.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
}

func testPermissionPrompt() permissionPromptData {
	return permissionPromptData{
		RequestID: "perm-1",
		Options: []permissionOptionData{
			{OptionID: "allow-once", Name: "Allow once", Kind: "allow_once"},
			{OptionID: "reject-once", Name: "Reject", Kind: "reject_once"},
		},
	}
}

func TestPermissionCloseKeepsUnderlyingDialog(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	under := dialog.NewSelector(&m.ui.st, dialogChoose, "Under", selectorItemsFromStrings([]string{"keep"}), false)
	m.ui.overlay.Push(under)
	m.ui.showPermission(testPermissionPrompt())
	m = step(t, m, escKey())
	if m.ui.overlay.Len() != 1 || m.ui.overlay.Top() != under {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
	if m.ui.permPrompt != nil {
		t.Fatal("permission prompt was not cleared")
	}
	calls := run.recordedPermissions()
	if len(calls) != 1 || calls[0] != [2]string{"perm-1", "reject-once"} {
		t.Fatalf("permissions = %#v", calls)
	}
}

func TestPermissionSelectionClearsPrompt(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.showPermission(testPermissionPrompt())
	m = step(t, m, enterKey())
	if m.ui.permPrompt != nil {
		t.Fatal("permission prompt was not cleared")
	}
	if m.ui.overlay.Len() != 0 {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
	under := dialog.NewSelector(&m.ui.st, dialogChoose, "Under", selectorItemsFromStrings([]string{"keep"}), false)
	m.ui.overlay.Push(under)
	m.ui.resolvePermission("perm-1")
	if m.ui.overlay.Len() != 1 || m.ui.overlay.Top() != under {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
}

func TestModelSelectionShowsQueuedPermission(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.openModelSelector()
	m.ui.queuePermission(testPermissionPrompt())
	if m.ui.overlay.Len() != 1 || m.ui.overlay.Top().ID() != dialogModel {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
	m = step(t, m, enterKey())
	if got := topDialogID(m); got != permissionID+"perm-1" {
		t.Fatalf("top = %q", got)
	}
}

func TestPermissionShownBeforeQueuedUI(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.openModelSelector()
	m.ui.queueUI(uiRequestData{RequestID: "ui-1", Kind: "select", Title: "Pick", Options: []string{"alpha"}})
	m.ui.queuePermission(testPermissionPrompt())
	if len(m.ui.prompts) != 2 {
		t.Fatalf("prompts = %d", len(m.ui.prompts))
	}
	m = step(t, m, escKey())
	if got := topDialogID(m); got != permissionID+"perm-1" {
		t.Fatalf("top = %q", got)
	}
	m = step(t, m, enterKey())
	if got := topDialogID(m); got != dialogUI+":ui-1" {
		t.Fatalf("top = %q", got)
	}
}
