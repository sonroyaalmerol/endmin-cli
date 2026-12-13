package tui

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
)

func TestStageModelsAddListedModel(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain(configops.SlotStage, "research", "a/one")
	m.app.models = []core.Model{{ID: "b/two", Name: "Two"}}
	m = runCommand(t, m, "/stage-models")
	if m.app.topSelector() == nil || m.app.overlay.Top() == nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.topSelector(), m.app.overlay.Top())
	}
	m = pickItem(t, m, "stage research")
	if m.app.topSelector() == nil {
		t.Fatalf("selector = %#v", m.app.topSelector())
	}
	m = pickItem(t, m, stageAdd)
	m = pickItem(t, m, "b/two")
	if !hasCall(cfg, "setchain stage research=a/one,b/two") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved stage research") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.topSelector() == nil || m.app.overlay.Top() == nil {
		t.Fatal("the action menu should reopen")
	}
}

func TestStageModelsAddCustomModel(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain(configops.SlotRole, "primary", "a/one")
	m = runCommand(t, m, "/stage-models")
	m = pickItem(t, m, "role primary")
	m = pickItem(t, m, stageAdd)
	m = pickItem(t, m, stageCustom)
	if askTop(m) == nil {
		t.Fatal("expected the custom model prompt")
	}
	m.ed.setValue("b")
	m = step(t, m, enterKey())
	if !hasCommitted(m, "model must be provider/id") {
		t.Fatalf("committed = %v", m.committed)
	}
	if hasCall(cfg, "setchain role primary=a/one,b") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	m = pickItem(t, m, stageAdd)
	m = pickItem(t, m, stageCustom)
	m.ed.setValue("b/two")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "setchain role primary=a/one,b/two") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
}

func TestStageModelsMoveAndRemove(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain(configops.SlotStage, "plan", "a/one", "b/two", "c/three")
	m = runCommand(t, m, "/stage-models")
	m = pickItem(t, m, "stage plan")
	m = pickItem(t, m, stageUp)
	m = pickItem(t, m, "1")
	if !hasCall(cfg, "setchain stage plan=b/two,a/one,c/three") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	m = pickItem(t, m, stageDown)
	m = pickItem(t, m, "0")
	if !hasCall(cfg, "setchain stage plan=a/one,b/two,c/three") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	m = pickItem(t, m, stageRemove)
	m = pickItem(t, m, "1")
	if !hasCall(cfg, "setchain stage plan=a/one,c/three") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
}

func TestStageModelsReset(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain(configops.SlotStage, "design", "a/one")
	m = runCommand(t, m, "/stage-models")
	m = pickItem(t, m, "stage design")
	m = pickItem(t, m, stageReset)
	if !hasCall(cfg, "resetchain stage design") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset stage design") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestStageModelsResetAll(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain(configops.SlotStage, "execute", "a/one")
	m = runCommand(t, m, "/stage-models reset")
	if m.app.topSelector() == nil {
		t.Fatalf("selector = %#v", m.app.topSelector())
	}
	m = pickItem(t, m, "yes")
	if !hasCall(cfg, "resetall") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset all stage models") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.topSelector() != nil || m.app.overlay.Top() != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.topSelector(), m.app.overlay.Top())
	}
}

func TestStageModelsUnavailable(t *testing.T) {
	m := New(t.Context(), Options{Cwd: "/home/tester/project"})
	m.listenHook = nil
	m = runCommand(t, m, "/stage-models")
	if !hasCommitted(m, "settings are not available") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestStageModelsEffectiveChains(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.chains = []configops.Slot{
		{Kind: configops.SlotStage, Name: "research", List: []string{"a/one", "b/two"}},
		{Kind: configops.SlotStage, Name: "design", List: []string{"a/one"}, Default: true},
		{Kind: configops.SlotRole, Name: "primary", List: []string{"a/one"}},
		{Kind: configops.SlotRole, Name: "execute", Default: true},
	}
	m.app.model = "c/three"
	m = runCommand(t, m, "/stage-models")
	values := map[string]string{}
	for _, item := range m.app.topSelector().Visible() {
		values[item.ID] = item.Value
	}
	if got := values["stage research"]; got != "a/one → b/two" {
		t.Fatalf("explicit chain = %q", got)
	}
	if got := values["stage design"]; got != "inherits primary: a/one" {
		t.Fatalf("inherited chain = %q", got)
	}
	if got := values["role execute"]; got != "uses session model (c/three)" {
		t.Fatalf("session chain = %q", got)
	}
	if got := values["stage research"]; strings.Contains(got, "inherits") {
		t.Fatalf("explicit chain should not inherit: %q", got)
	}
}

func TestStageAddPickerListsModelRows(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain(configops.SlotStage, "research")
	m.app.rows = []modelRow{{ID: "a/one", Provider: "a", Name: "One"}}
	m.app.models = rowsToModels(m.app.rows)
	m = runCommand(t, m, "/stage-models")
	m = pickItem(t, m, "stage research")
	m = pickItem(t, m, stageAdd)
	if m.app.topSelector() == nil {
		t.Fatal("expected the add picker")
	}
	if len(m.app.topSelector().Visible()) != 2 {
		t.Fatalf("items = %#v", m.app.topSelector().Visible())
	}
	first := m.app.topSelector().Visible()[0]
	if first.ID != "a/one" || first.Label != "one" || first.Tag != "[a]" {
		t.Fatalf("first = %#v", first)
	}
	if last := m.app.topSelector().Visible()[len(m.app.topSelector().Visible())-1]; last.ID != stageCustom {
		t.Fatalf("last = %#v", last)
	}
	m = pickItem(t, m, "a/one")
	if !hasCall(cfg, "setchain stage research=a/one") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
}

func TestStageSlotMenuDoneCloses(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain(configops.SlotStage, "research")
	m = runCommand(t, m, "/stage-models")
	m = pickItem(t, m, "stage research")
	if m.app.overlay.Top() == nil || !m.app.pick.keep {
		t.Fatal("the slot menu should stay open")
	}
	m = pickItem(t, m, stageDone)
	if m.app.topSelector() != nil || m.app.overlay.Top() != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.topSelector(), m.app.overlay.Top())
	}
}
