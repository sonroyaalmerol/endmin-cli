package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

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
	cfg.seedChain("primary", "test/one", "test/three")
	m.models = []core.Model{{ID: "test/one", Name: "One"}, {ID: "test/two", Name: "Two"}}
	m.model = "test/one"
	m.ui.openModelSelector()
	m.ui.topSelector().SetCursorID("test/two")
	m = step(t, m, ctrlKey('s'))
	if m.ui.model != "test/two" {
		t.Fatalf("model = %q", m.ui.model)
	}
	if !hasCall(cfg, "setchain primary=test/two,test/one,test/three") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved as primary model") {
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

// itemIDs lists the ids of the selector rows in display order.
func itemIDs(items []selectorItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func TestScopedModelsListsAllRolePools(t *testing.T) {
	m, _ := newDialogApp(t)
	m = runCommand(t, m, "/scoped-models")
	sel := m.ui.topSelector()
	if sel == nil || sel.ID() != dialogScoped {
		t.Fatalf("selector = %#v", sel)
	}
	got := itemIDs(sel.Visible())
	want := make([]string, 0, len(spec.AllRoles))
	for _, r := range spec.AllRoles {
		want = append(want, r.String())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	view := stripped(sel.Render(120))
	for _, text := range []string{scopedTitle, scopedSubtitle} {
		if !strings.Contains(view, text) {
			t.Fatalf("view = %q, want %q", view, text)
		}
	}
}

func TestScopedModelsAddAndReset(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain("scout", "test/one")
	m.ui.rows = []modelRow{
		{ID: "test/one", Provider: "test"},
		{ID: "test/two", Provider: "test"},
	}
	m.ui.models = rowsToModels(m.ui.rows)
	m = runCommand(t, m, "/scoped-models")
	m = pickItem(t, m, "scout")
	m = pickItem(t, m, scopedAdd)
	if sel := m.ui.topSelector(); sel == nil || sel.ID() != dialogScopedAdd {
		t.Fatalf("selector = %#v", sel)
	}
	m = pickItem(t, m, "test/two")
	if !hasCall(cfg, "setchain scout=test/one,test/two") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved scout") {
		t.Fatalf("committed = %v", m.committed)
	}
	m = pickItem(t, m, scopedReset)
	if !hasCall(cfg, "resetchain scout") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset scout") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestScopedModelsAntigravityFiltering(t *testing.T) {
	rows := []modelRow{
		{ID: "antigravity/g1", Provider: "antigravity"},
		{ID: "test/one", Provider: "test"},
	}
	impl, _ := newDialogApp(t)
	impl.ui.rows = rows
	impl.ui.models = rowsToModels(rows)
	impl = runCommand(t, impl, "/scoped-models")
	impl = pickItem(t, impl, "implementer")
	impl = pickItem(t, impl, scopedAdd)
	if sel := impl.ui.topSelector(); sel == nil || sel.ID() != dialogScopedAdd {
		t.Fatalf("selector = %#v", sel)
	}
	ids := itemIDs(impl.ui.topSelector().Visible())
	if !slices.Contains(ids, "antigravity/g1") {
		t.Fatalf("implementer candidates = %v", ids)
	}
	if slices.Contains(ids, "test/one") {
		t.Fatalf("implementer candidates = %v", ids)
	}

	scout, _ := newDialogApp(t)
	scout.ui.rows = rows
	scout.ui.models = rowsToModels(rows)
	scout = runCommand(t, scout, "/scoped-models")
	scout = pickItem(t, scout, "scout")
	scout = pickItem(t, scout, scopedAdd)
	if sel := scout.ui.topSelector(); sel == nil || sel.ID() != dialogScopedAdd {
		t.Fatalf("selector = %#v", sel)
	}
	ids = itemIDs(scout.ui.topSelector().Visible())
	if !slices.Contains(ids, "test/one") {
		t.Fatalf("scout candidates = %v", ids)
	}
	if slices.Contains(ids, "antigravity/g1") {
		t.Fatalf("scout candidates = %v", ids)
	}
}

func TestScopedModelsResetAll(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain("scout", "test/one")
	m = runCommand(t, m, "/scoped-models reset")
	m = pickItem(t, m, "yes")
	if !hasCall(cfg, "resetall") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset all scoped models") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestCycleModelUsesTheScopedList(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.opts.Config = newFakeConfig().seedChain("primary", "test/one", "test/two")
	m.ui.model = "test/one"
	m = step(t, m, ctrlKey('p'))
	if m.ui.model != "test/two" {
		t.Fatalf("model = %q", m.ui.model)
	}
}

func TestCycleModelSkipsUnknownScopedModels(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.opts.Config = newFakeConfig().seedChain("primary", "gone/model")
	m.ui.model = "test/one"
	m = step(t, m, ctrlKey('p'))
	if m.ui.model != "test/two" {
		t.Fatalf("model = %q", m.ui.model)
	}
}

func spaceKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeySpace}
}
