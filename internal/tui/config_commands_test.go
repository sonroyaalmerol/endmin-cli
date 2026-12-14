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
	if m.ui.topSelector() == nil {
		t.Fatalf("no selector for %q", id)
	}
	found := false
	for i, item := range m.ui.topSelector().Visible() {
		if item.ID == id {
			m.ui.topSelector().SetCursor(i)
			found = true
		}
	}
	if !found {
		t.Fatalf("selector has no %q: %#v", id, m.ui.topSelector().Visible())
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
	cfg.seed("log.level", "info")
	m = runCommand(t, m, "/settings")
	if m.ui.topSelector() == nil {
		t.Fatalf("selector = %#v", m.ui.overlay.Top())
	}
	m = pickItem(t, m, "log.level")
	if got := cfg.value("log.level"); got != "warn" {
		t.Fatalf("log.level = %q", got)
	}
	if !hasCall(cfg, "set log.level=warn") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved log.level=warn; restart endmin to apply") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.ui.topSelector() == nil || m.ui.topSelector() == nil {
		t.Fatalf("selector = %#v dialog = %#v", m.ui.topSelector(), m.ui.overlay.Top())
	}
	m = step(t, m, escKey())
	if m.ui.overlay.Len() != 0 {
		t.Fatalf("selector = %#v dialog = %#v", m.ui.topSelector(), m.ui.overlay.Top())
	}
}

func TestSettingsEnumCyclesInline(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("log.level", "info")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "log.level")
	if m.ui.topSelector() == nil {
		t.Fatalf("selector = %#v dialog = %#v", m.ui.topSelector(), m.ui.overlay.Top())
	}
	if got := cfg.value("log.level"); got != "warn" {
		t.Fatalf("log.level = %q", got)
	}
	item, ok := m.ui.topSelector().Selected()
	if !ok || item.ID != "log.level" || item.Value != "warn" {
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
	m.ui.topSelector().SetCursorID("fs.advertise")
	m = step(t, m, spaceKey())
	if got := cfg.value("fs.advertise"); got != "true" {
		t.Fatalf("fs.advertise = %q", got)
	}
	if m.ui.topSelector() == nil || m.ui.topSelector() == nil {
		t.Fatalf("selector = %#v", m.ui.topSelector())
	}
	item, ok := m.ui.topSelector().Selected()
	if !ok || item.Value != "true" {
		t.Fatalf("selected = %#v", item)
	}
}

func TestSettingsModelValidationKeepsTheAsk(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("default.model", "test/one")
	m.ui.models = []core.Model{{ID: "test/one"}}
	m.ui.rows = []modelRow{{ID: "test/one", Provider: "test"}}
	m = runCommand(t, m, "/settings")
	m.ui.topSelector().SetQuery("default.model")
	m.ui.topSelector().Refilter()
	m = pickItem(t, m, "default.model")
	if askTop(m) == nil {
		t.Fatal("expected an ask")
	}
	m.ed.setValue("foo")
	m = step(t, m, enterKey())
	if askTop(m) == nil {
		t.Fatal("the ask closed on invalid input")
	}
	if askTop(m).Err() == "" {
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
	if m.ui.topSelector() == nil || m.ui.topSelector() == nil {
		t.Fatalf("selector = %#v", m.ui.topSelector())
	}
	if m.ui.topSelector().Query() != "default.model" {
		t.Fatalf("query = %q", m.ui.topSelector().Query())
	}
}

func TestSettingsEffortValidation(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("default.effort", "high")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "default.effort")
	m.ed.setValue("bogus")
	m = step(t, m, enterKey())
	if askTop(m) == nil || askTop(m).Err() == "" {
		t.Fatalf("dialog = %#v", m.ui.overlay.Top())
	}
	if cfg.value("default.effort") != "high" {
		t.Fatalf("default.effort = %q", cfg.value("default.effort"))
	}
}

func TestSettingsOverrideWarning(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seedFlag("log.level", "warn", "flag")
	m = runCommand(t, m, "/settings")
	m.ui.topSelector().SetCursorID("log.level")
	m = step(t, m, enterKey())
	if !hasCommitted(m, "log.level is set by --log-level") {
		t.Fatalf("committed = %v", m.committed)
	}
	if got := cfg.value("log.level"); got != "error" {
		t.Fatalf("log.level = %q", got)
	}
}

func TestSettingsCtrlRUnsets(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("agy.path", "/opt/agy")
	m = runCommand(t, m, "/settings")
	m.ui.topSelector().SetCursorID("agy.path")
	m = step(t, m, ctrlKey('r'))
	if !hasCall(cfg, "unset agy.path") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset agy.path") {
		t.Fatalf("committed = %v", m.committed)
	}
	if m.ui.topSelector() == nil || m.ui.topSelector() == nil {
		t.Fatalf("selector = %#v", m.ui.topSelector())
	}
}

func TestSettingsAskHeader(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("agy.path", "/opt/agy")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "agy.path")
	view := stripped(m.view())
	for _, want := range []string{"agy.path", "Path to the agy binary.", settingsAskHint} {
		if !strings.Contains(view, want) {
			t.Fatalf("view = %q, want %q", view, want)
		}
	}
	if strings.Contains(view, "Type a message") {
		t.Fatalf("view = %q", view)
	}
}

func TestSettingItemTagsAndDoc(t *testing.T) {
	cfg := newFakeConfig().seedDefault("fs.advertise").seedFlag("web.addr", "0.0.0.0:1", "flag")
	entries, err := cfg.Settings()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]selectorItem{}
	for _, entry := range entries {
		seen[entry.Key] = settingItem(entry)
	}
	if got := seen["fs.advertise"]; got.Tag != "default restart" || !strings.Contains(got.Doc, "(default false)") {
		t.Fatalf("item = %#v", got)
	}
	if got := seen["web.addr"]; got.Tag != "flag restart" || got.Value != "0.0.0.0:1" {
		t.Fatalf("item = %#v", got)
	}
}

func TestSettingsTextEditRestart(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("agy.path", "agy --foo")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "agy.path")
	if askTop(m) == nil {
		t.Fatal("expected an ask prompt")
	}
	if m.ed.value() != "agy --foo" {
		t.Fatalf("editor = %q", m.ed.value())
	}
	m.ed.setValue("acp --bar")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "set agy.path=acp --bar") {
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

func TestConfigCommandsUnavailable(t *testing.T) {
	m := New(t.Context(), Options{Cwd: "/home/tester/project"})
	m.listenHook = nil
	m = runCommand(t, m, "/settings")
	if !hasCommitted(m, "settings are not available") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestReloadRefreshesDefaultsAndModels(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("default.model", "new/model")
	cfg.seed("default.effort", "high")
	cfg.seed("models.cycle", `["a/one","b/two"]`)
	m.ui.models = []core.Model{{ID: "old/model"}}
	m.ui.opts.Backend = &fakeBackend{models: []core.Model{{ID: "new/model"}}}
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
	if !hasCommitted(m, "reloaded; restart-scoped settings need a restart") {
		t.Fatalf("committed = %v", m.committed)
	}
}
