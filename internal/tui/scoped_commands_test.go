package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func altKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Mod: tea.ModAlt}
}

func TestEffortAliasOpensTheSelector(t *testing.T) {
	m, _ := newDialogApp(t)
	m = runCommand(t, m, "/effort")
	if sel := m.ui.topSelector(); sel == nil || sel.ID() != dialogEffort {
		t.Fatalf("selector = %#v", sel)
	}
	if m.ui.topSelector() == nil || len(m.ui.topSelector().Visible()) != len(effortLevels) {
		t.Fatalf("items = %#v", m.ui.topSelector())
	}
}

func TestSelectorCtrlSSavesTheDefaultModel(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.models = []core.Model{{ID: "test/one", Name: "One"}, {ID: "test/two", Name: "Two"}}
	m.model = "test/one"
	m.ui.openModelSelector()
	m.ui.topSelector().SetCursorID("test/two")
	m = step(t, m, ctrlKey('s'))
	if m.ui.model != "test/two" {
		t.Fatalf("model = %q", m.ui.model)
	}
	if !hasCall(cfg, "set default.model=test/two") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved as default") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.ui.topSelector() != nil {
		t.Fatalf("selector = %#v", m.ui.topSelector())
	}
}

func TestSelectorCtrlSSavesTheDefaultEffort(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.ui.openEffortSelector()
	m.ui.topSelector().SetCursorID("high")
	m = step(t, m, ctrlKey('s'))
	if m.ui.effort != "high" {
		t.Fatalf("effort = %q", m.ui.effort)
	}
	if !hasCall(cfg, "set default.effort=high") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved as default") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestSelectorCtrlSWithoutConfig(t *testing.T) {
	m := New(t.Context(), Options{Cwd: "/home/tester/project"})
	m.listenHook = nil
	m.models = []core.Model{{ID: "test/one"}}
	m.ui.openModelSelector()
	m = step(t, m, ctrlKey('s'))
	if !hasCommitted(m, "settings are not available") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.ui.model != "test/one" {
		t.Fatalf("model = %q", m.ui.model)
	}
}

func TestScopedModelsSave(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.models = []core.Model{{ID: "test/one"}, {ID: "test/two"}, {ID: "test/three"}}
	m.cycle = []string{"test/two"}
	m = runCommand(t, m, "/scoped-models")
	if m.ui.topSelector() == nil || m.ui.overlay.Top() == nil {
		t.Fatalf("selector = %#v dialog = %#v", m.ui.topSelector(), m.ui.overlay.Top())
	}
	if len(m.ui.topSelector().Visible()) != 3 || m.ui.topSelector().Visible()[0].ID != "test/two" {
		t.Fatalf("items = %#v", m.ui.topSelector().Visible())
	}
	m = step(t, m, enterKey())
	m.ui.topSelector().SetCursorID("test/one")
	m = step(t, m, enterKey())
	m = step(t, m, ctrlKey('s'))
	if !hasCall(cfg, "set models.cycle=test/one") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !slices.Equal(m.ui.cycle, []string{"test/one"}) {
		t.Fatalf("cycle = %v", m.ui.cycle)
	}
	if m.ui.topSelector() != nil || m.ui.overlay.Top() != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.ui.topSelector(), m.ui.overlay.Top())
	}
}

func TestScopedModelsClearUnsaves(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.models = []core.Model{{ID: "test/one"}}
	m.cycle = []string{"test/one"}
	m = runCommand(t, m, "/scoped-models")
	m = step(t, m, ctrlKey('x'))
	m = step(t, m, ctrlKey('s'))
	if !hasCall(cfg, "unset models.cycle") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if len(m.ui.cycle) != 0 {
		t.Fatalf("cycle = %v", m.ui.cycle)
	}
}

func TestScopedModelsSelectAllAndMove(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.models = []core.Model{{ID: "test/one"}, {ID: "test/two"}}
	m = runCommand(t, m, "/scoped-models")
	m = step(t, m, ctrlKey('a'))
	if !m.ui.topSelector().Visible()[0].Current || !m.ui.topSelector().Visible()[1].Current {
		t.Fatalf("items = %#v", m.ui.topSelector().Visible())
	}
	m = step(t, m, altKey(tea.KeyDown))
	m = step(t, m, ctrlKey('s'))
	if !hasCall(cfg, "set models.cycle=test/two,test/one") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
}

func TestScopedModelsEscAppliesToSession(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.models = []core.Model{{ID: "test/one"}}
	m.cycle = []string{"test/one"}
	m = runCommand(t, m, "/scoped-models")
	m = step(t, m, enterKey())
	m = step(t, m, escKey())
	if m.ui.topSelector() != nil || m.ui.overlay.Top() != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.ui.topSelector(), m.ui.overlay.Top())
	}
	if len(cfg.callsMade()) != 0 {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if len(m.ui.cycle) != 0 {
		t.Fatalf("cycle = %v", m.ui.cycle)
	}
}

func TestCycleModelUsesTheScopedList(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.cycle = []string{"test/two"}
	m.ui.model = "test/one"
	m = step(t, m, ctrlKey('p'))
	if m.ui.model != "test/two" {
		t.Fatalf("model = %q", m.ui.model)
	}
}

func TestCycleModelSkipsUnknownScopedModels(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.cycle = []string{"gone/model"}
	m.ui.model = "test/one"
	m = step(t, m, ctrlKey('p'))
	if m.ui.model != "test/two" {
		t.Fatalf("model = %q", m.ui.model)
	}
}

func spaceKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeySpace}
}

func TestScopedModelsHeaderAndStatus(t *testing.T) {
	m, _ := newDialogApp(t)
	m.ui.rows = []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
	}
	m.ui.models = rowsToModels(m.ui.rows)
	m = runCommand(t, m, "/scoped-models")
	view := stripped(m.ui.topSelector().Render(80))
	for _, want := range []string{scopedTitle, scopedSubtitle, "[test]", "all enabled"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view = %q, want %q", view, want)
		}
	}
	if m.ui.topSelector() == nil || m.ui.overlay.Top() == nil || !m.ui.pick.keep {
		t.Fatalf("selector = %#v dialog = %#v", m.ui.topSelector(), m.ui.overlay.Top())
	}
}

func TestScopedModelsSpaceTogglesAndStatus(t *testing.T) {
	m, _ := newDialogApp(t)
	m.ui.rows = []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
	}
	m.ui.models = rowsToModels(m.ui.rows)
	m = runCommand(t, m, "/scoped-models")
	m = step(t, m, spaceKey())
	view := stripped(m.ui.topSelector().Render(80))
	if !strings.Contains(view, "1 of 2 enabled") {
		t.Fatalf("view = %q", view)
	}
	if !m.ui.topSelector().Visible()[0].Current {
		t.Fatalf("items = %#v", m.ui.topSelector().Visible())
	}
}

func TestScopedModelsToggleProvider(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.ui.rows = []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
		{ID: "other/x", Provider: "other"},
	}
	m.ui.models = rowsToModels(m.ui.rows)
	m = runCommand(t, m, "/scoped-models")
	m.ui.topSelector().SetCursorID("test/one")
	m = step(t, m, ctrlKey('p'))
	view := stripped(m.ui.topSelector().Render(80))
	if !strings.Contains(view, "2 of 3 enabled") {
		t.Fatalf("view = %q", view)
	}
	m = step(t, m, ctrlKey('s'))
	if !hasCall(cfg, "set models.cycle=test/one,test/two") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
}

func TestModelsMsgRefillsOpenScopedSelector(t *testing.T) {
	m, _ := newDialogApp(t)
	m.ui.rows = []modelRow{{ID: "test/one", Provider: "test"}}
	m.ui.models = rowsToModels(m.ui.rows)
	m = runCommand(t, m, "/scoped-models")
	m = step(t, m, spaceKey())
	m = step(t, m, modelsMsg{gen: m.modelsGen, rows: []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
	}})
	if m.ui.topSelector() == nil {
		t.Fatal("selector closed")
	}
	m.ui.topSelector().SetCursorID("test/two")
	m = step(t, m, spaceKey())
	item, ok := m.ui.topSelector().Selected()
	if !ok || !item.Current {
		t.Fatalf("selected = %#v", item)
	}
	view := stripped(m.ui.topSelector().Render(80))
	if !strings.Contains(view, "all enabled") {
		t.Fatalf("view = %q", view)
	}
}
