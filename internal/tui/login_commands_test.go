package tui

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
)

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
	cfg.providers = []configops.ProviderStatus{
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
	cfg.providers = []configops.ProviderStatus{{Name: "anthropic", Label: "Anthropic"}}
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
	cfg.providers = []configops.ProviderStatus{{Name: "anthropic", Label: "Anthropic"}}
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

func findItem(items []selectorItem, id string) (selectorItem, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return selectorItem{}, false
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
	cfg.providers = []configops.ProviderStatus{{Name: "anthropic", Configured: true, Source: "env"}}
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
	cfg.providers = []configops.ProviderStatus{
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
