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
	m = pickItem(t, m, "driver")
	if got := cfg.value("driver"); got != "api" {
		t.Fatalf("driver = %q", got)
	}
	if !hasCall(cfg, "set driver=api") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved driver=api; restart endmin to apply") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.sel == nil || m.app.selKind != selDialog {
		t.Fatalf("selector = %#v dialog = %#v", m.app.sel, m.app.dlg)
	}
	m = step(t, m, escKey())
	if m.app.sel != nil || m.app.dlg != nil {
		t.Fatalf("selector = %#v dialog = %#v", m.app.sel, m.app.dlg)
	}
}

func TestSettingsEnumCyclesInline(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("log.level", "info")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "log.level")
	if m.app.dlg == nil || m.app.sel == nil || m.app.selKind != selDialog {
		t.Fatalf("selector = %#v dialog = %#v", m.app.sel, m.app.dlg)
	}
	if got := cfg.value("log.level"); got != "warn" {
		t.Fatalf("log.level = %q", got)
	}
	item, ok := m.app.sel.selected()
	if !ok || item.id != "log.level" || item.value != "warn" {
		t.Fatalf("selected = %#v", item)
	}
	if !hasCommitted(m, "saved log.level=warn") {
		t.Fatalf("committed = %v", m.committed)
	}
	if !hasCommitted(m, "restart endmin to apply") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestSettingsBoolCyclesOnSpace(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("fs.advertise", "false")
	m = runCommand(t, m, "/settings")
	m.app.sel.setCursorID("fs.advertise")
	m = step(t, m, spaceKey())
	if got := cfg.value("fs.advertise"); got != "true" {
		t.Fatalf("fs.advertise = %q", got)
	}
	if m.app.sel == nil || m.app.selKind != selDialog {
		t.Fatalf("selector = %#v", m.app.sel)
	}
	item, ok := m.app.sel.selected()
	if !ok || item.value != "true" {
		t.Fatalf("selected = %#v", item)
	}
}

func TestSettingsModelValidationKeepsTheAsk(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("default.model", "test/one")
	m.app.models = []core.Model{{ID: "test/one"}}
	m.app.rows = []modelRow{{ID: "test/one", Provider: "test"}}
	m = runCommand(t, m, "/settings")
	m.app.sel.query = "default.model"
	m.app.sel.refilter()
	m = pickItem(t, m, "default.model")
	if m.app.dlg == nil || m.app.dlg.ask == nil {
		t.Fatal("expected an ask")
	}
	m.ed.setValue("foo")
	m = step(t, m, enterKey())
	if m.app.dlg == nil || m.app.dlg.ask == nil {
		t.Fatal("the ask closed on invalid input")
	}
	if m.app.dlg.ask.err == "" {
		t.Fatal("expected a validation error")
	}
	if m.ed.value() != "foo" {
		t.Fatalf("editor = %q", m.ed.value())
	}
	if cfg.value("default.model") != "test/one" {
		t.Fatalf("default.model = %q", cfg.value("default.model"))
	}
	view := stripped(m.view())
	if !strings.Contains(view, "provider/id") {
		t.Fatalf("view = %q", view)
	}
	if strings.Contains(view, "Type a message") {
		t.Fatalf("view = %q", view)
	}
	m = step(t, m, escKey())
	if m.app.sel == nil || m.app.selKind != selDialog {
		t.Fatalf("selector = %#v", m.app.sel)
	}
	if m.app.sel.query != "default.model" {
		t.Fatalf("query = %q", m.app.sel.query)
	}
}

func TestSettingsEffortValidation(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("default.effort", "high")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "default.effort")
	m.ed.setValue("bogus")
	m = step(t, m, enterKey())
	if m.app.dlg == nil || m.app.dlg.ask == nil || m.app.dlg.ask.err == "" {
		t.Fatalf("dialog = %#v", m.app.dlg)
	}
	if cfg.value("default.effort") != "high" {
		t.Fatalf("default.effort = %q", cfg.value("default.effort"))
	}
}

func TestSettingsOverrideWarning(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedFlag("driver", "agy", "flag")
	m = runCommand(t, m, "/settings")
	m.app.sel.setCursorID("driver")
	m = step(t, m, enterKey())
	if !hasCommitted(m, "driver is set by --driver") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestSettingsCtrlRUnsets(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("driver.command", "npx agent")
	m = runCommand(t, m, "/settings")
	m.app.sel.setCursorID("driver.command")
	m = step(t, m, ctrlKey('r'))
	if !hasCall(cfg, "unset driver.command") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset driver.command") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.app.sel == nil || m.app.selKind != selDialog {
		t.Fatalf("selector = %#v", m.app.sel)
	}
}

func TestSettingsAskHeader(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("driver.command", "npx agent")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "driver.command")
	view := stripped(m.view())
	for _, want := range []string{"driver.command", "Command used by the agy and acp drivers.", settingsAskHint} {
		if !strings.Contains(view, want) {
			t.Fatalf("view = %q, want %q", view, want)
		}
	}
	if strings.Contains(view, "Type a message") {
		t.Fatalf("view = %q", view)
	}
}

func TestSettingItemTagsAndDoc(t *testing.T) {
	cfg := newFakeConfig().seedDefault("fs.advertise").seedFlag("driver", "agy", "flag")
	entries, err := cfg.Settings()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]selectorItem{}
	for _, entry := range entries {
		seen[entry.Key] = settingItem(entry)
	}
	if got := seen["fs.advertise"]; got.tag != "default restart" || !strings.Contains(got.doc, "(default false)") {
		t.Fatalf("item = %#v", got)
	}
	if got := seen["driver"]; got.tag != "flag restart" || got.value != "agy" {
		t.Fatalf("item = %#v", got)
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
