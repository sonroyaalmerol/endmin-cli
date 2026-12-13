package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func runCommand(t *testing.T, m Model, text string) Model {
	t.Helper()
	m.ed.setValue(text)
	return step(t, m, enterKey())
}

func pickItem(t *testing.T, m Model, id string) Model {
	t.Helper()
	if m.app.sel == nil {
		t.Fatalf("no selector for %q", id)
	}
	found := false
	for i, item := range m.app.sel.visible {
		if item.id == id {
			m.app.sel.cursor = i
			found = true
		}
	}
	if !found {
		t.Fatalf("selector has no %q: %#v", id, m.app.sel.visible)
	}
	return step(t, m, enterKey())
}

func hasCall(cfg *fakeConfig, want string) bool {
	return slices.Contains(cfg.callsMade(), want)
}

func hasCommitted(m Model, want string) bool {
	return strings.Contains(strings.Join(m.committed, "\n"), want)
}

func TestSettingsEnumEdit(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("driver", "agy")
	m = runCommand(t, m, "/settings")
	if m.app.selKind != selDialog {
		t.Fatalf("selector = %#v", m.app.selKind)
	}
	m = pickItem(t, m, "driver")
	m = pickItem(t, m, "api")
	if got := cfg.value("driver"); got != "api" {
		t.Fatalf("driver = %q", got)
	}
	if !hasCall(cfg, "set driver=api") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved driver=api; restart endmin to apply") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.sel != nil || m.app.dlg != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.sel, m.app.dlg)
	}
}

func TestSettingsEnumPicksCloseDialog(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("log.level", "info")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "log.level")
	if m.app.dlg == nil || m.app.sel == nil || m.app.selKind != selDialog {
		t.Fatalf("selector = %#v dialog = %#v", m.app.sel, m.app.dlg)
	}
	m = pickItem(t, m, "debug")
	if m.app.sel != nil || m.app.dlg != nil || m.app.selKind != selNone {
		t.Fatalf("selector = %#v kind = %#v dialog = %#v", m.app.sel, m.app.selKind, m.app.dlg)
	}
	if !hasCommitted(m, "saved log.level=debug") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestSettingsTextEditRestart(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("driver.command", "agy --foo")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "driver.command")
	if m.app.dlg == nil || m.app.dlg.ask == nil {
		t.Fatal("expected an ask prompt")
	}
	if m.ed.value() != "agy --foo" {
		t.Fatalf("editor = %q", m.ed.value())
	}
	m.ed.setValue("acp --bar")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "set driver.command=acp --bar") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "restart endmin to apply") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestSettingsReset(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("default.model", "test/one")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "default.model")
	m.ed.setValue("")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "unset default.model") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset default.model") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestSettingsListEdit(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("models.cycle", `["a/one","b/two"]`)
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "models.cycle")
	if m.ed.value() != "a/one,b/two" {
		t.Fatalf("editor = %q", m.ed.value())
	}
	m.ed.setValue("c/three,d/four")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "set models.cycle=c/three,d/four") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
}

func TestDriverApiClosesDialog(t *testing.T) {
	m, cfg := newDialogApp(t)
	m = runCommand(t, m, "/driver api")
	if m.app.sel != nil || m.app.dlg != nil || m.app.ed.mask {
		t.Fatalf("selector = %#v dialog = %#v", m.app.sel, m.app.dlg)
	}
	if !hasCall(cfg, "set driver=api") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved driver=api; restart endmin to apply") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestDriverAcpPostsNoticeBeforePrompt(t *testing.T) {
	m, _ := newDialogApp(t)
	m.ed.setValue("draft")
	m = runCommand(t, m, "/driver acp")
	if !hasCommitted(m, "saved driver=acp; restart endmin to apply") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.dlg == nil || m.app.dlg.ask == nil {
		t.Fatalf("dialog = %#v", m.app.dlg)
	}
	m = step(t, m, escKey())
	if m.app.dlg != nil || m.app.ed.mask {
		t.Fatalf("dialog = %#v", m.app.dlg)
	}
}

func TestDriverFlow(t *testing.T) {
	m, cfg := newDialogApp(t)
	m = runCommand(t, m, "/driver acp")
	if got := cfg.value("driver"); got != "acp" {
		t.Fatalf("driver = %q", got)
	}
	if m.app.dlg == nil || m.app.dlg.ask == nil {
		t.Fatal("expected the command prompt")
	}
	m.ed.setValue("npx agent")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "set driver=acp") || !hasCall(cfg, "set driver.command=npx agent") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "restart endmin to apply") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestDriverSelectorMarksCurrent(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("driver", "acp")
	m = runCommand(t, m, "/driver")
	if m.app.selKind != selDialog {
		t.Fatalf("selector = %#v", m.app.selKind)
	}
	found := false
	for _, item := range m.app.sel.visible {
		if item.id == "acp" && item.label == "✓ acp" {
			found = true
		}
	}
	if !found {
		t.Fatalf("items = %#v", m.app.sel.visible)
	}
}

func TestDriverRejectsUnknown(t *testing.T) {
	m, cfg := newDialogApp(t)
	m = runCommand(t, m, "/driver nonsense")
	if calls := cfg.callsMade(); len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
	if !hasCommitted(m, "unknown nonsense") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestConfigCommandsUnavailable(t *testing.T) {
	m := New(t.Context(), Options{Cwd: "/home/tester/project"})
	m.listenHook = nil
	m = runCommand(t, m, "/settings")
	if !hasCommitted(m, "settings are not available") {
		t.Fatalf("committed = %v", m.committed)
	}
	m = runCommand(t, m, "/driver")
	if !hasCommitted(m, "settings are not available") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestReloadRefreshesDefaultsAndModels(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("default.model", "new/model")
	cfg.seed("default.effort", "high")
	cfg.seed("models.cycle", `["a/one","b/two"]`)
	m.app.models = []core.Model{{ID: "old/model"}}
	m.app.opts.Backend = &fakeBackend{models: []core.Model{{ID: "new/model"}}}
	m = runCommand(t, m, "/reload")
	if m.model != "new/model" || m.effort != "high" {
		t.Fatalf("model = %q effort = %q", m.model, m.effort)
	}
	if !slices.Equal(m.cycle, []string{"a/one", "b/two"}) {
		t.Fatalf("cycle = %v", m.cycle)
	}
	if len(m.models) != 1 || m.models[0].ID != "new/model" {
		t.Fatalf("models = %#v", m.models)
	}
	if !hasCommitted(m, "reloaded; driver changes need a restart") {
		t.Fatalf("committed = %v", m.committed)
	}
}
