package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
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

func TestDialogWaitsForPendingPrompt(t *testing.T) {
	m, _ := newDialogApp(t)
	sel := NewSelector(&m.ui.st, permissionID+"perm-1", "Permission", DialogItemsFromStrings([]string{"allow"}), false)
	m.ui.overlay.Push(sel)
	m.ui.choose("Settings", DialogItemsFromStrings([]string{"driver"}), false, func(DialogItem) tea.Cmd {
		return nil
	})
	if m.ui.overlay.Top() != sel || m.ui.overlay.Len() != 1 {
		t.Fatalf("dialogs = %d", m.ui.overlay.Len())
	}
	if !strings.Contains(stripped(m.view()), "finish the pending prompt first") {
		t.Fatalf("view = %q", stripped(m.view()))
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
	m.ui.chooseKeep("Pick", DialogItemsFromStrings([]string{"alpha", "beta"}), false, func(item DialogItem) tea.Cmd {
		picks++
		m.ui.topSelector().SetItemsKeep([]DialogItem{{ID: item.ID, Label: item.ID + "!"}})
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
	under := NewSelector(&m.ui.st, dialogChoose, "Under", DialogItemsFromStrings([]string{"keep"}), false)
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
	under := NewSelector(&m.ui.st, dialogChoose, "Under", DialogItemsFromStrings([]string{"keep"}), false)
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

var (
	_ Dialog = (*Selector)(nil)
	_ Dialog = (*Ask)(nil)
	_ Dialog = (*Prompt)(nil)
)

type stubDialog struct {
	id     string
	action DialogAction
	text   string
}

func (s *stubDialog) ID() string {
	return s.id
}

func (s *stubDialog) HandleMsg(tea.Msg) DialogAction {
	return s.action
}

func (s *stubDialog) Render(width int) string {
	return s.text
}

func TestOverlayPushPopAndRouting(t *testing.T) {
	var o Overlay
	if o.Top() != nil || o.Len() != 0 {
		t.Fatal("an empty overlay has a top")
	}
	first := &stubDialog{id: "first", action: ActionNone{}, text: "first"}
	second := &stubDialog{id: "second", action: ActionClose{}, text: "second"}
	o.Push(first)
	o.Push(second)
	if o.Len() != 2 || o.Top() != second || !o.Contains("first") || o.Contains("missing") {
		t.Fatalf("overlay = %#v", o)
	}
	if got := o.Render(80); got != "second" {
		t.Fatalf("render = %q", got)
	}
	if _, ok := o.HandleMsg(nil).(ActionClose); !ok {
		t.Fatal("routing did not reach the top dialog")
	}
	if o.Len() != 1 || o.Top() != first {
		t.Fatalf("close did not pop the top: len = %d", o.Len())
	}
	if o.Pop() != first || o.Len() != 0 || o.Pop() != nil {
		t.Fatal("pop did not unwind the stack")
	}
}

type valueError struct{}

func (*valueError) Error() string {
	return "bad value"
}

func testStyles() *Styles {
	st := NewStyles()
	return &st
}

func dialogPressKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code}
}

func dialogTypeKey(code rune, text string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Text: text}
}

func testSelector() *Selector {
	return NewSelector(testStyles(), "test", "Models", []DialogItem{
		{ID: "alpha", Label: "alpha"},
		{ID: "beta", Label: "beta", Detail: "fast"},
		{ID: "gamma", Label: "gamma"},
	}, true)
}

func TestSelectorNavigation(t *testing.T) {
	s := testSelector()
	if item, ok := s.Selected(); !ok || item.ID != "alpha" {
		t.Fatalf("selected = %#v", item)
	}
	if _, _, handled := s.update(dialogPressKey(tea.KeyDown)); !handled {
		t.Fatal("down should be handled")
	}
	if item, _ := s.Selected(); item.ID != "beta" {
		t.Fatalf("selected = %#v", item)
	}
	s.update(dialogPressKey(tea.KeyDown))
	s.update(dialogPressKey(tea.KeyDown))
	if item, _ := s.Selected(); item.ID != "alpha" {
		t.Fatalf("expected wrapping, got %#v", item)
	}
	s.update(dialogPressKey(tea.KeyUp))
	if item, _ := s.Selected(); item.ID != "gamma" {
		t.Fatalf("expected upward wrapping, got %#v", item)
	}
}

func TestSelectorFilter(t *testing.T) {
	s := testSelector()
	s.update(dialogTypeKey('b', "b"))
	s.update(dialogTypeKey('e', "e"))
	if len(s.visible) != 1 || s.visible[0].ID != "beta" {
		t.Fatalf("visible = %#v", s.visible)
	}
	s.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(s.visible) != 1 || s.visible[0].ID != "beta" {
		t.Fatalf("visible after backspace = %#v", s.visible)
	}
	s.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(s.visible) != 3 {
		t.Fatalf("visible after clearing = %#v", s.visible)
	}
}

func TestSelectorEnterAndCancel(t *testing.T) {
	s := testSelector()
	s.update(dialogPressKey(tea.KeyDown))
	item, cancel, handled := s.update(dialogPressKey(tea.KeyEnter))
	if !handled || cancel || item == nil || item.ID != "beta" {
		t.Fatalf("enter = %#v %v %v", item, cancel, handled)
	}
	item, cancel, handled = s.update(dialogPressKey(tea.KeyEscape))
	if !handled || !cancel || item != nil {
		t.Fatalf("esc = %#v %v %v", item, cancel, handled)
	}
	if action, ok := s.HandleMsg(dialogPressKey(tea.KeyEscape)).(ActionClose); !ok {
		t.Fatalf("handle esc = %#v", action)
	}
}

func TestSelectorPaging(t *testing.T) {
	items := make([]DialogItem, 0, 20)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		items = append(items, DialogItem{ID: name, Label: name})
	}
	s := NewSelector(testStyles(), "test", "pick", items, false)
	s.update(dialogPressKey(tea.KeyPgDown))
	if item, _ := s.Selected(); item.ID != "k" {
		t.Fatalf("selected after pgdown = %#v", item)
	}
	s.update(dialogPressKey(tea.KeyPgUp))
	if item, _ := s.Selected(); item.ID != "a" {
		t.Fatalf("selected after pgup = %#v", item)
	}
}

func TestSelectorEmptyMessage(t *testing.T) {
	s := NewSelector(testStyles(), "test", "Models", nil, true)
	s.SetEmpty("no models")
	view := stripped(s.Render(60))
	if !strings.Contains(view, "no models") {
		t.Fatalf("view = %q", view)
	}
	if strings.Contains(view, "(0/0)") {
		t.Fatalf("view = %q", view)
	}
}

func askTop(m Model) *Ask {
	ask, _ := m.ui.overlay.Top().(*Ask)
	return ask
}

func topDialogID(m Model) string {
	d := m.ui.overlay.Top()
	if d == nil {
		return ""
	}
	return d.ID()
}

func spacingDialogs() map[string]Dialog {
	label := strings.Repeat("a-long-selector-label-that-needs-truncation ", 3)
	doc := strings.Repeat("the dialog documentation wraps inside the chrome ", 4)
	sel := NewSelector(testStyles(), "test", "A very long selector title that must fit", []DialogItem{
		{ID: "one", Label: label, Detail: strings.Repeat("detail ", 8), Tag: "[tag]", Current: true, Doc: doc},
		{ID: "two", Label: "short", Detail: "fast"},
	}, true)
	sel.SetSubtitle(label)
	sel.SetStatus(label)
	ask := NewAsk(testStyles(), "ask", "A very long question that must fit the dialog width", false)
	ask.Doc = doc
	ask.Hint = "enter save · esc cancel · empty resets"
	ask.SetErr(label)
	prompt := NewPrompt(testStyles(), "prompt", strings.Repeat("A long prompt title that wraps across rows ", 4))
	return map[string]Dialog{"selector": sel, "ask": ask, "prompt": prompt}
}

func TestDialogTitlesStartAtTheGutter(t *testing.T) {
	for _, width := range []int{20, 40, 60, 120} {
		for name, d := range spacingDialogs() {
			out := stripped(d.Render(width))
			first := strings.Split(out, "\n")[0]
			if !strings.HasPrefix(first, strings.Repeat(" ", Gutter)) {
				t.Fatalf("%s at %d title = %q", name, width, first)
			}
			if strings.HasPrefix(first, strings.Repeat(" ", Gutter+1)) {
				t.Fatalf("%s at %d title = %q", name, width, first)
			}
		}
	}
}

type longDialog struct {
	id   string
	text string
}

func (d *longDialog) ID() string {
	return d.id
}

func (d *longDialog) HandleMsg(tea.Msg) DialogAction {
	return ActionNone{}
}

func (d *longDialog) Render(int) string {
	return d.text
}

func TestOverlayClipsToTheWidth(t *testing.T) {
	var o Overlay
	o.Push(&longDialog{id: "long", text: strings.Repeat("x", 200)})
	assertFits(t, "overlay", o.Render(20), 20)
}
