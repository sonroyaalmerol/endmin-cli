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
	if sel := m.app.topSelector(); sel == nil || sel.ID() != dialogEffort {
		t.Fatalf("selector = %#v", sel)
	}
	if m.app.topSelector() == nil || len(m.app.topSelector().Visible()) != len(effortLevels) {
		t.Fatalf("items = %#v", m.app.topSelector())
	}
}

func TestSelectorCtrlSSavesTheDefaultModel(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.models = []core.Model{{ID: "test/one", Name: "One"}, {ID: "test/two", Name: "Two"}}
	m.model = "test/one"
	m.app.openModelSelector()
	m.app.topSelector().SetCursorID("test/two")
	m = step(t, m, ctrlKey('s'))
	if m.app.model != "test/two" {
		t.Fatalf("model = %q", m.app.model)
	}
	if !hasCall(cfg, "set default.model=test/two") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved as default") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.topSelector() != nil {
		t.Fatalf("selector = %#v", m.app.topSelector())
	}
}

func TestSelectorCtrlSSavesTheDefaultEffort(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.app.openEffortSelector()
	m.app.topSelector().SetCursorID("high")
	m = step(t, m, ctrlKey('s'))
	if m.app.effort != "high" {
		t.Fatalf("effort = %q", m.app.effort)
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
	m.app.openModelSelector()
	m = step(t, m, ctrlKey('s'))
	if !hasCommitted(m, "settings are not available") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.model != "test/one" {
		t.Fatalf("model = %q", m.app.model)
	}
}

func TestScopedModelsSave(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.models = []core.Model{{ID: "test/one"}, {ID: "test/two"}, {ID: "test/three"}}
	m.cycle = []string{"test/two"}
	m = runCommand(t, m, "/scoped-models")
	if m.app.topSelector() == nil || m.app.overlay.Top() == nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.topSelector(), m.app.overlay.Top())
	}
	if len(m.app.topSelector().Visible()) != 3 || m.app.topSelector().Visible()[0].ID != "test/two" {
		t.Fatalf("items = %#v", m.app.topSelector().Visible())
	}
	m = step(t, m, enterKey())
	m.app.topSelector().SetCursorID("test/one")
	m = step(t, m, enterKey())
	m = step(t, m, ctrlKey('s'))
	if !hasCall(cfg, "set models.cycle=test/one") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !slices.Equal(m.app.cycle, []string{"test/one"}) {
		t.Fatalf("cycle = %v", m.app.cycle)
	}
	if m.app.topSelector() != nil || m.app.overlay.Top() != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.topSelector(), m.app.overlay.Top())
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
	if len(m.app.cycle) != 0 {
		t.Fatalf("cycle = %v", m.app.cycle)
	}
}

func TestScopedModelsSelectAllAndMove(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.models = []core.Model{{ID: "test/one"}, {ID: "test/two"}}
	m = runCommand(t, m, "/scoped-models")
	m = step(t, m, ctrlKey('a'))
	if !m.app.topSelector().Visible()[0].Current || !m.app.topSelector().Visible()[1].Current {
		t.Fatalf("items = %#v", m.app.topSelector().Visible())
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
	if m.app.topSelector() != nil || m.app.overlay.Top() != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.topSelector(), m.app.overlay.Top())
	}
	if len(cfg.callsMade()) != 0 {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if len(m.app.cycle) != 0 {
		t.Fatalf("cycle = %v", m.app.cycle)
	}
}

func TestCycleModelUsesTheScopedList(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.app.cycle = []string{"test/two"}
	m.app.model = "test/one"
	m = step(t, m, ctrlKey('p'))
	if m.app.model != "test/two" {
		t.Fatalf("model = %q", m.app.model)
	}
}

func TestCycleModelSkipsUnknownScopedModels(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.app.cycle = []string{"gone/model"}
	m.app.model = "test/one"
	m = step(t, m, ctrlKey('p'))
	if m.app.model != "test/two" {
		t.Fatalf("model = %q", m.app.model)
	}
}

func spaceKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeySpace}
}

func TestScopedModelsHeaderAndStatus(t *testing.T) {
	m, _ := newDialogApp(t)
	m.app.rows = []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
	}
	m.app.models = rowsToModels(m.app.rows)
	m = runCommand(t, m, "/scoped-models")
	view := stripped(m.app.topSelector().Render(80))
	for _, want := range []string{scopedTitle, scopedSubtitle, "[test]", "all enabled"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view = %q, want %q", view, want)
		}
	}
	if m.app.topSelector() == nil || m.app.overlay.Top() == nil || !m.app.pick.keep {
		t.Fatalf("selector = %#v dialog = %#v", m.app.topSelector(), m.app.overlay.Top())
	}
}

func TestScopedModelsSpaceTogglesAndStatus(t *testing.T) {
	m, _ := newDialogApp(t)
	m.app.rows = []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
	}
	m.app.models = rowsToModels(m.app.rows)
	m = runCommand(t, m, "/scoped-models")
	m = step(t, m, spaceKey())
	view := stripped(m.app.topSelector().Render(80))
	if !strings.Contains(view, "1 of 2 enabled") {
		t.Fatalf("view = %q", view)
	}
	if !m.app.topSelector().Visible()[0].Current {
		t.Fatalf("items = %#v", m.app.topSelector().Visible())
	}
}

func TestScopedModelsToggleProvider(t *testing.T) {
	m, cfg := newDialogApp(t)
	m.app.rows = []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
		{ID: "other/x", Provider: "other"},
	}
	m.app.models = rowsToModels(m.app.rows)
	m = runCommand(t, m, "/scoped-models")
	m.app.topSelector().SetCursorID("test/one")
	m = step(t, m, ctrlKey('p'))
	view := stripped(m.app.topSelector().Render(80))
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
	m.app.rows = []modelRow{{ID: "test/one", Provider: "test"}}
	m.app.models = rowsToModels(m.app.rows)
	m = runCommand(t, m, "/scoped-models")
	m = step(t, m, spaceKey())
	m = step(t, m, modelsMsg{gen: m.modelsGen, rows: []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
	}})
	if m.app.topSelector() == nil {
		t.Fatal("selector closed")
	}
	m.app.topSelector().SetCursorID("test/two")
	m = step(t, m, spaceKey())
	item, ok := m.app.topSelector().Selected()
	if !ok || !item.Current {
		t.Fatalf("selected = %#v", item)
	}
	view := stripped(m.app.topSelector().Render(80))
	if !strings.Contains(view, "all enabled") {
		t.Fatalf("view = %q", view)
	}
}
