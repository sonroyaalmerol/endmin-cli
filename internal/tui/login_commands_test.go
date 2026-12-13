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
	if m.app.dlg == nil || m.app.dlg.ask == nil {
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
	if !hasCommitted(m, "saved key for anthropic") {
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
	if m.app.dlg != nil || m.ed.mask {
		t.Fatalf("dialog = %#v mask = %v", m.app.dlg, m.ed.mask)
	}
}

func TestLoginSelectorListsAntigravityFirst(t *testing.T) {
	m, cfg := newDialogApp(t)
	cfg.providers = []configops.ProviderStatus{{Name: "anthropic", Label: "Anthropic"}}
	m = runCommand(t, m, "/login")
	if m.app.sel == nil || len(m.app.sel.visible) < 2 {
		t.Fatalf("items = %#v", m.app.sel)
	}
	if m.app.sel.visible[0].id != agyProvider {
		t.Fatalf("items = %#v", m.app.sel.visible)
	}
	m = pickItem(t, m, "anthropic")
	if m.app.dlg == nil || m.app.dlg.ask == nil || !m.ed.mask {
		t.Fatal("expected the api key prompt")
	}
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
	if m.app.dlg == nil || m.app.dlg.ask == nil {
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
	if m.app.dlg == nil || m.app.dlg.ask == nil {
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
	if m.app.sel == nil {
		t.Fatal("expected the logout selector")
	}
	ids := make([]string, 0, len(m.app.sel.visible))
	for _, item := range m.app.sel.visible {
		ids = append(ids, item.id)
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
	if m.app.sel == nil || len(m.app.sel.visible) != 1 || m.app.sel.visible[0].id != agyProvider {
		t.Fatalf("items = %#v", m.app.sel)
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
	cfg.seed("driver", "agy")
	m = runCommand(t, m, "/providers")
	text := strings.Join(m.committed, "\n")
	for _, want := range []string{
		"✓ anthropic (Anthropic) [secret]",
		"✗ openai [OPENAI_API_KEY unset]",
		"antigravity: me@example.com",
		"driver: agy",
		"companion: agy companion when driver=api and agy is on PATH",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("committed missing %q:\n%s", want, text)
		}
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
	if m.app.sel == nil || len(m.app.sel.visible) != 1 || m.app.sel.visible[0].id != agyProvider {
		t.Fatalf("items = %#v", m.app.sel)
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
	if !hasCommitted(m, "antigravity: connected") {
		t.Fatalf("committed = %v", m.committed)
	}
}

func TestLoginCommandsUnavailable(t *testing.T) {
	m := New(t.Context(), Options{Cwd: "/home/tester/project"})
	m.listenHook = nil
	for _, command := range []string{"/login", "/logout", "/providers", "/stage-models"} {
		m = runCommand(t, m, command)
		if !hasCommitted(m, "settings are not available") {
			t.Fatalf("%s committed = %v", command, m.committed)
		}
	}
}
