package webui

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const (
	loopbackAddr = "127.0.0.1:41000"
	remoteAddr   = "203.0.113.5:41000"
)

func newSettingsServer(t *testing.T) (*Server, *settings.Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	c, err := core.New(core.WithAgentDir(dir))
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	s := New(c, Options{
		Logger:     slog.New(slog.DiscardHandler),
		AgentDir:   dir,
		DefaultCwd: dir,
		Settings:   store,
	})
	t.Cleanup(s.Close)
	return s, store
}

func configForm(t *testing.T, s *Server, target string, form url.Values, addr string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = addr
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func TestConfigSettingsLoopbackSetPersists(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/default.model", url.Values{"value": {"live-model"}}, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("POST setting status = %d, want 303", resp.Code)
	}
	value, err := store.String("default.model")
	if err != nil {
		t.Fatalf("store.String: %v", err)
	}
	if value != "live-model" {
		t.Fatalf("default.model = %q, want live-model", value)
	}
	page := get(t, s, "/config", nil)
	if !strings.Contains(page.Body.String(), "default.model") {
		t.Fatal("config page does not list default.model")
	}
}

func TestConfigSettingsInvalidValueRejected(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/driver", url.Values{"value": {"nope"}}, loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST invalid status = %d, want 422", resp.Code)
	}
	if !strings.Contains(resp.Body.String(), "must be one of") {
		t.Fatalf("invalid response missing the inline error: %s", resp.Body.String())
	}
	entry, err := store.Get("driver")
	if err != nil {
		t.Fatalf("store.Get: %v", err)
	}
	if entry.Source != settings.SourceDefault || entry.Value != "agy" {
		t.Fatalf("driver = %+v, want the untouched default", entry)
	}
}

func TestConfigSettingsRemoteForbidden(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/default.model", url.Values{"value": {"remote-model"}}, remoteAddr)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("remote POST status = %d, want 403", resp.Code)
	}
	entry, err := store.Get("default.model")
	if err != nil {
		t.Fatalf("store.Get: %v", err)
	}
	if entry.Source != settings.SourceDefault {
		t.Fatalf("remote write persisted: %+v", entry)
	}
}

func TestConfigSettingsRemoteWritesRejectedOverWeb(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/"+settingsRemoteWrites, url.Values{"value": {"true"}}, loopbackAddr)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("remote write toggle status = %d, want 403", resp.Code)
	}
	allowed, err := store.Bool(settingsRemoteWrites)
	if err != nil {
		t.Fatalf("store.Bool: %v", err)
	}
	if allowed {
		t.Fatal("web.remote_config_writes was persisted from the web UI")
	}
}

func TestConfigSettingsReset(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.Set("log.level", "debug"); err != nil {
		t.Fatalf("store.Set: %v", err)
	}
	resp := configForm(t, s, "/config/settings/log.level/reset", url.Values{}, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("reset status = %d, want 303", resp.Code)
	}
	entry, err := store.Get("log.level")
	if err != nil {
		t.Fatalf("store.Get: %v", err)
	}
	if entry.Source != settings.SourceDefault || entry.Value != "info" {
		t.Fatalf("log.level = %+v, want the default", entry)
	}
}

func TestConfigSecretNeverRendered(t *testing.T) {
	s, store := newSettingsServer(t)
	secret := "sk-live-secret-value-98765"
	resp := configForm(t, s, "/config/secrets/provider/openai", url.Values{"action": {"save"}, "value": {secret}}, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("secret POST status = %d, want 303", resp.Code)
	}
	value, ok, err := store.Secret("provider/openai")
	if err != nil {
		t.Fatalf("store.Secret: %v", err)
	}
	if !ok || value != secret {
		t.Fatalf("stored secret = %q %v, want the posted value", value, ok)
	}
	page := get(t, s, "/config", nil)
	body := page.Body.String()
	if strings.Contains(body, secret) {
		t.Fatal("config page leaks the stored secret")
	}
	if !strings.Contains(body, "provider/openai") {
		t.Fatal("config page does not list the provider secret")
	}
}

func TestConfigSecretDelete(t *testing.T) {
	s, store := newSettingsServer(t)
	secret := "sk-remove-me-123456789"
	if err := store.SetSecret("provider/openai", secret); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	resp := configForm(t, s, "/config/secrets/provider/openai", url.Values{"action": {"delete"}}, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("secret delete status = %d, want 303", resp.Code)
	}
	if _, ok, err := store.Secret("provider/openai"); err != nil || ok {
		t.Fatalf("secret still stored: ok=%v err=%v", ok, err)
	}
}

func TestConfigModelsRejectsBadJSON(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/models", url.Values{"doc": {"{not json"}}, loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad models status = %d, want 422", resp.Code)
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("bad model config persisted: %q", doc)
	}
}

func TestConfigModelsPersists(t *testing.T) {
	s, store := newSettingsServer(t)
	doc := `{"driver":"api","providers":{"openai":{"apiKeyEnv":"OPENAI_API_KEY"}}}`
	resp := configForm(t, s, "/config/models", url.Values{"doc": {doc}}, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("models POST status = %d, want 303", resp.Code)
	}
	stored, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if !strings.Contains(string(stored), "openai") {
		t.Fatalf("model config not persisted: %q", stored)
	}
	page := get(t, s, "/config", nil)
	if !strings.Contains(page.Body.String(), "provider/openai") {
		t.Fatal("config page does not offer a key for the new provider")
	}
}

func TestConfigSettingsMissingStore(t *testing.T) {
	s, _, _ := newTestServer(t)
	resp := configForm(t, s, "/config/settings/default.model", url.Values{"value": {"x"}}, loopbackAddr)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("setting without a store status = %d, want 404", resp.Code)
	}
}

func TestWorkspaceComposerUsesLiveDefaults(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.Set("default.model", "deepseek-live"); err != nil {
		t.Fatalf("store.Set: %v", err)
	}
	body := get(t, s, "/workspace", nil).Body.String()
	if !strings.Contains(body, "deepseek-live") {
		t.Fatal("new-run composer does not use the live default model")
	}
	if err := store.Set("default.model", "deepseek-next"); err != nil {
		t.Fatalf("store.Set: %v", err)
	}
	body = get(t, s, "/workspace", nil).Body.String()
	if !strings.Contains(body, "deepseek-next") {
		t.Fatal("new-run composer did not pick up the updated default model")
	}
}
