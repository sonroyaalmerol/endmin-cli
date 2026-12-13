package tui

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
)

func TestStageModelsAddListedModel(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedChain(configops.SlotStage, "research", "a/one")
	m.app.models = []core.Model{{ID: "b/two", Name: "Two"}}
	m = runCommand(t, m, "/stage-models")
	if m.app.selKind != selDialog || m.app.dlg == nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.selKind, m.app.dlg)
	}
	m = pickItem(t, m, "stage research")
	if m.app.selKind != selDialog {
		t.Fatalf("selector = %#v", m.app.selKind)
	}
	m = pickItem(t, m, stageAdd)
	m = pickItem(t, m, "b/two")
	if !hasCall(cfg, "setchain stage research=a/one,b/two") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved stage research") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.sel == nil || m.app.dlg == nil {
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
	if m.app.dlg == nil || m.app.dlg.ask == nil {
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
	if m.app.selKind != selDialog {
		t.Fatalf("selector = %#v", m.app.selKind)
	}
	m = pickItem(t, m, "yes")
	if !hasCall(cfg, "resetall") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset all stage models") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.sel != nil || m.app.dlg != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.sel, m.app.dlg)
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
