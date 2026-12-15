package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"slices"
	"strings"
	"testing"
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
	if m.ui.topSelector() == nil || m.ui.overlay.Top() == nil {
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
	if m.ui.topSelector() == nil || m.ui.overlay.Top() == nil {
		t.Fatalf("selector = %#v", m.ui.topSelector())
	}
	item, ok := m.ui.topSelector().Selected()
	if !ok || item.Value != "true" {
		t.Fatalf("selected = %#v", item)
	}
}

func TestSettingsModelValidationKeepsTheAsk(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("default.effort", "high")
	m.ui.models = []core.Model{{ID: "test/one"}}
	m.ui.rows = []modelRow{{ID: "test/one", Provider: "test"}}
	m = runCommand(t, m, "/settings")
	m.ui.topSelector().SetQuery("default.effort")
	m.ui.topSelector().Refilter()
	m = pickItem(t, m, "default.effort")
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
	if cfg.value("default.effort") != "high" {
		t.Fatalf("default.effort = %q", cfg.value("default.effort"))
	}
	view := stripped(m.view())
	if !strings.Contains(view, askTop(m).Err()) {
		t.Fatalf("view = %q", view)
	}
	if strings.Contains(view, "Type a message") {
		t.Fatalf("view = %q", view)
	}
	m = step(t, m, escKey())
	if m.ui.topSelector() == nil || m.ui.overlay.Top() == nil {
		t.Fatalf("selector = %#v", m.ui.topSelector())
	}
	if m.ui.topSelector().Query() != "default.effort" {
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
	if m.ui.topSelector() == nil || m.ui.overlay.Top() == nil {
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
	seen := map[string]DialogItem{}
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
	cfg.seed("default.effort", "high")
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "default.effort")
	m.ed.setValue("")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "unset default.effort") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "reset default.effort") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestSettingsListEdit(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.seed("skills.enabled", `["skill-one","skill-two"]`)
	m = runCommand(t, m, "/settings")
	m = pickItem(t, m, "skills.enabled")
	if m.ed.value() != "skill-one,skill-two" {
		t.Fatalf("editor = %q", m.ed.value())
	}
	m.ed.setValue("skill-three,skill-four")
	step(t, m, enterKey())
	if !hasCall(cfg, "set skills.enabled=skill-three,skill-four") {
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
	cfg.seedChain("primary", "new/model", "b/two")
	cfg.seed("default.effort", "high")
	m.ui.models = []core.Model{{ID: "old/model"}}
	m.ui.opts.Backend = &fakeBackend{models: []core.Model{{ID: "new/model"}}}
	m = runCommand(t, m, "/reload")
	if m.model != "new/model" || m.effort != "high" {
		t.Fatalf("model = %q effort = %q", m.model, m.effort)
	}
	if len(m.models) != 1 || m.models[0].ID != "new/model" {
		t.Fatalf("models = %#v", m.models)
	}
	if !hasCommitted(m, "reloaded; restart-scoped settings need a restart") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestLoginSecretNeverLeaks(t *testing.T) {
	m, cfg := newDialogApp(t)
	key := "sk-live-supersecret"
	m = runCommand(t, m, "/login anthropic")
	if askTop(m) == nil {
		t.Fatal("expected the api key prompt")
	}
	if !m.ed.mask {
		t.Fatal("the api key prompt should be masked")
	}
	m.ed.setValue(key)
	if !strings.Contains(stripped(m.view()), "••••") {
		t.Fatalf("view missing the mask:\n%s", stripped(m.view()))
	}
	m = step(t, m, enterKey())
	if !hasCall(cfg, "login anthropic") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "logged in to anthropic") {
		t.Fatalf("committed = %v", m.committed)
	}
	outputs := map[string]string{
		"committed": strings.Join(m.committed, "\n"),
		"view":      stripped(m.view()),
		"history":   strings.Join(m.ed.history, "\n"),
		"kill":      m.ed.kill,
		"editor":    m.ed.value(),
		"calls":     strings.Join(cfg.callsMade(), "\n"),
	}
	for name, text := range outputs {
		if strings.Contains(text, key) {
			t.Fatalf("%s leaked the api key: %q", name, text)
		}
	}
	if m.journal != nil {
		t.Fatal("login must not open a session journal")
	}
	if m.ui.overlay.Top() != nil || m.ed.mask {
		t.Fatalf("dialog = %#v mask = %v", m.ui.overlay.Top(), m.ed.mask)
	}
}

func TestLoginProviderListStatus(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.providers = []settings.ProviderStatus{
		{Name: "anthropic", Label: "Anthropic", EnvVar: "ANTHROPIC_API_KEY", Configured: true, Source: "secret"},
		{Name: "openai", Label: "OpenAI", EnvVar: "OPENAI_API_KEY", Configured: true, Source: "env"},
		{Name: "google", Label: "Google", EnvVar: "GOOGLE_API_KEY", Configured: true, Source: "file"},
		{Name: "deepseek", Label: "DeepSeek", EnvVar: "DEEPSEEK_API_KEY"},
	}
	m = runCommand(t, m, "/login")
	if m.ui.topSelector() == nil {
		t.Fatal("expected the provider list")
	}
	if !m.ui.topSelector().Filter() {
		t.Fatal("the provider list needs a filter")
	}
	values := map[string]string{}
	for _, item := range m.ui.topSelector().Visible() {
		values[item.ID] = item.Value
	}
	for id, want := range map[string]string{
		"anthropic": "✓ stored",
		"openai":    "✓ env ($OPENAI_API_KEY)",
		"google":    "✓ file",
		"deepseek":  "• not configured",
	} {
		if !strings.Contains(values[id], want) {
			t.Fatalf("%s value = %q", id, values[id])
		}
	}
	m = pickItem(t, m, "anthropic")
	if askTop(m) == nil {
		t.Fatal("expected the api key prompt")
	}
	if askTop(m).Prompt != "Anthropic API key" {
		t.Fatalf("prompt = %q", askTop(m).Prompt)
	}
	if askTop(m).Hint != "$ANTHROPIC_API_KEY" {
		t.Fatalf("hint = %q", askTop(m).Hint)
	}
	if !m.ed.mask {
		t.Fatal("the api key prompt should be masked")
	}
	view := stripped(m.view())
	if !strings.Contains(view, "Anthropic API key") || !strings.Contains(view, "$ANTHROPIC_API_KEY") {
		t.Fatalf("ask view = %q", view)
	}
	if strings.Contains(view, "Type a message") {
		t.Fatal("the ask kept the editor placeholder")
	}
}

func TestLoginMethodChooserOnlyWhenAgyAvailable(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.providers = []settings.ProviderStatus{{Name: "anthropic", Label: "Anthropic"}}
	m = runCommand(t, m, "/login")
	if m.ui.topSelector() == nil {
		t.Fatal("expected the provider list")
	}
	for _, item := range m.ui.topSelector().Visible() {
		if item.ID == loginAccount || item.ID == loginAPIKey {
			t.Fatalf("the method chooser appeared without agy: %#v", m.ui.topSelector().Visible())
		}
	}
	m, cfg = newDialogApp(t)
	cfg.agyReady = true
	cfg.providers = []settings.ProviderStatus{{Name: "anthropic", Label: "Anthropic"}}
	m = runCommand(t, m, "/login")
	if m.ui.topSelector() == nil || len(m.ui.topSelector().Visible()) != 2 {
		t.Fatalf("items = %#v", m.ui.topSelector())
	}
	if m.ui.topSelector().Visible()[0].ID != loginAccount || m.ui.topSelector().Visible()[1].ID != loginAPIKey {
		t.Fatalf("items = %#v", m.ui.topSelector().Visible())
	}
	m = pickItem(t, m, loginAPIKey)
	if m.ui.topSelector() == nil || !m.ui.topSelector().Filter() || m.ui.topSelector() == nil {
		t.Fatalf("selector = %#v", m.ui.topSelector())
	}
	if _, ok := findItem(m.ui.topSelector().Visible(), "anthropic"); !ok {
		t.Fatalf("items = %#v", m.ui.topSelector().Visible())
	}
}

func findItem(items []DialogItem, id string) (DialogItem, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return DialogItem{}, false
}

func TestAgyLoginFlow(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.agyReady = true
	cfg.agyURL = "https://example.test/auth"
	cfg.agyEmail = "me@example.com"
	m = runCommand(t, m, "/login antigravity")
	if !hasCommitted(m, "https://example.test/auth") {
		t.Fatalf("committed = %v", m.committed)
	}
	if askTop(m) == nil {
		t.Fatal("expected the code prompt")
	}
	if m.ed.mask {
		t.Fatal("the code prompt should not be masked")
	}
	m.ed.setValue("the-code")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "agycomplete the-code") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "Connected as me@example.com") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestAgyLoginPasteFallback(t *testing.T) {
	m, cfg := newDialogApp(t)
	m = runCommand(t, m, "/login antigravity")
	if askTop(m) == nil {
		t.Fatal("expected the token prompt")
	}
	if !m.ed.mask {
		t.Fatal("the token prompt should be masked")
	}
	if !strings.Contains(stripped(m.view()), "paste the antigravity token") {
		t.Fatalf("view = %q", stripped(m.view()))
	}
	m.ed.setValue("token-123")
	m = step(t, m, enterKey())
	if !hasCall(cfg, "agytoken") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "saved the antigravity token") {
		t.Fatalf("committed = %v", m.committed)
	}
	if strings.Contains(strings.Join(m.committed, "\n"), "token-123") {
		t.Fatal("the token leaked into the transcript")
	}
}

func TestLogoutListsStoredProviders(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.stored = []string{"anthropic", "openai"}
	m = runCommand(t, m, "/logout")
	if m.ui.topSelector() == nil {
		t.Fatal("expected the logout selector")
	}
	ids := make([]string, 0, len(m.ui.topSelector().Visible()))
	for _, item := range m.ui.topSelector().Visible() {
		ids = append(ids, item.ID)
	}
	if len(ids) != 2 || ids[0] != "anthropic" || ids[1] != "openai" {
		t.Fatalf("ids = %v", ids)
	}
	m = pickItem(t, m, "anthropic")
	if !hasCall(cfg, "logout anthropic") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "logged out anthropic") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestLogoutIncludesAntigravityIdentity(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.identity = "me@example.com"
	m = runCommand(t, m, "/logout")
	if m.ui.topSelector() == nil || len(m.ui.topSelector().Visible()) != 1 || m.ui.topSelector().Visible()[0].ID != agyProvider {
		t.Fatalf("items = %#v", m.ui.topSelector())
	}
	m = pickItem(t, m, agyProvider)
	if !hasCall(cfg, "agylogout") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "logged out antigravity") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestLogoutNotesRemainingSource(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.stored = []string{"anthropic"}
	cfg.providers = []settings.ProviderStatus{{Name: "anthropic", Configured: true, Source: "env"}}
	m = runCommand(t, m, "/logout")
	m = pickItem(t, m, "anthropic")
	if !hasCommitted(m, "logged out anthropic; still configured via env") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestLogoutNothingStored(t *testing.T) {
	m, _ := newDialogApp(t)
	m = runCommand(t, m, "/logout")
	if !hasCommitted(m, "nothing to log out") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestProvidersCommandShowsStatus(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.providers = []settings.ProviderStatus{
		{Name: "anthropic", Label: "Anthropic", Configured: true, Source: "secret"},
		{Name: "openai", EnvVar: "OPENAI_API_KEY"},
	}
	cfg.identity = "me@example.com"
	m = runCommand(t, m, "/providers")
	text := stripped(strings.Join(m.committed, "\n"))
	for _, want := range []string{
		"✓ Anthropic",
		"stored",
		"• openai",
		"not configured ($OPENAI_API_KEY)",
		"✓ antigravity",
		"me@example.com",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("committed missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "companion:") {
		t.Fatalf("providers kept the companion line:\n%s", text)
	}
	if strings.Contains(text, "driver") {
		t.Fatalf("providers kept the driver line:\n%s", text)
	}
	if strings.Index(text, "Anthropic") > strings.Index(text, "openai") {
		t.Fatalf("configured providers must come first:\n%s", text)
	}
}

func TestAgyLoginPasteEmptyReportsTheRealError(t *testing.T) {
	m, _ := newDialogApp(t)
	m = runCommand(t, m, "/login antigravity")
	m = step(t, m, enterKey())
	if !hasCommitted(m, "paste the antigravity token first") {
		t.Fatalf("committed = %v", m.committed)
	}
	if hasCommitted(m, "Could not reach Google") {
		t.Fatalf("committed mislabeled the error: %v", m.committed)
	}
}

func TestLogoutIncludesAntigravityToken(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.connected = true
	m = runCommand(t, m, "/logout")
	if m.ui.topSelector() == nil || len(m.ui.topSelector().Visible()) != 1 || m.ui.topSelector().Visible()[0].ID != agyProvider {
		t.Fatalf("items = %#v", m.ui.topSelector())
	}
	m = pickItem(t, m, agyProvider)
	if !hasCall(cfg, "agylogout") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if !hasCommitted(m, "logged out antigravity") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestProvidersShowsConnectedWithoutIdentity(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.connected = true
	m = runCommand(t, m, "/providers")
	text := stripped(strings.Join(m.committed, "\n"))
	if !strings.Contains(text, "antigravity") || !strings.Contains(text, "connected") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestLoginCommandsUnavailable(t *testing.T) {
	m := New(t.Context(), Options{Cwd: "/home/tester/project"})
	m.listenHook = nil
	for _, command := range []string{"/login", "/logout", "/providers", "/scoped-models"} {
		m = runCommand(t, m, command)
		if !hasCommitted(m, "settings are not available") {
			t.Fatalf("%s committed = %v", command, m.committed)
		}
	}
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
func itemIDs(items []DialogItem) []string {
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
