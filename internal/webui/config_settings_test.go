package webui

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const (
	loopbackAddr = "127.0.0.1:41000"
	remoteAddr   = "203.0.113.5:41000"
)

func newSettingsServer(t *testing.T) (*Server, *settings.Store) {
	return newSettingsServerOptions(t, nil)
}

func newSettingsServerOptions(t *testing.T, mutate func(*Options)) (*Server, *settings.Store) {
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
	// Point agy at a path inside the temp dir that never exists: these tests must
	// never spawn the host's real agy CLI, nor touch the network through it.
	c, err := core.New(core.WithAgentDir(dir), core.WithAgyPath(filepath.Join(dir, "no-agy")))
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	opts := Options{
		Logger:     slog.New(slog.DiscardHandler),
		AgentDir:   dir,
		DefaultCwd: dir,
		Settings:   store,
	}
	if mutate != nil {
		mutate(&opts)
	}
	s := New(c, opts)
	t.Cleanup(s.Close)
	return s, store
}

func configForm(t *testing.T, s *Server, target string, form url.Values, addr string) *httptest.ResponseRecorder {
	t.Helper()
	return configFormHeaders(t, s, target, form, addr, nil)
}

func configFormHeaders(t *testing.T, s *Server, target string, form url.Values, addr string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = addr
	for key, value := range header {
		req.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func TestConfigSettingsLoopbackSetPersists(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/default.effort", url.Values{"value": {"high"}}, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("POST setting status = %d, want 303", resp.Code)
	}
	value, err := store.String("default.effort")
	if err != nil {
		t.Fatalf("store.String: %v", err)
	}
	if value != "high" {
		t.Fatalf("default.effort = %q, want high", value)
	}
	page := get(t, s, "/config", nil)
	if !strings.Contains(page.Body.String(), "default.effort") {
		t.Fatal("config page does not list default.effort")
	}
}

func TestConfigSettingsInvalidValueRejected(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/log.level", url.Values{"value": {"nope"}}, loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST invalid status = %d, want 422", resp.Code)
	}
	if !strings.Contains(resp.Body.String(), "must be one of") {
		t.Fatalf("invalid response missing the inline error: %s", resp.Body.String())
	}
	entry, err := store.Get("log.level")
	if err != nil {
		t.Fatalf("store.Get: %v", err)
	}
	if entry.Source != settings.SourceDefault || entry.Value != "info" {
		t.Fatalf("log.level = %+v, want the untouched default", entry)
	}
}

func TestConfigSettingsRemoteForbidden(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/default.effort", url.Values{"value": {"high"}}, remoteAddr)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("remote POST status = %d, want 403", resp.Code)
	}
	entry, err := store.Get("default.effort")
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
	resp := configForm(t, s, "/config/settings/default.effort", url.Values{"value": {"x"}}, loopbackAddr)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("setting without a store status = %d, want 404", resp.Code)
	}
}

func TestConfigDefaultModelNotEditable(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/default.model", url.Values{"value": {"zai/glm-5"}}, loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST default.model status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "model assignments card") {
		t.Fatalf("rejection is missing the assignments hint: %s", resp.Body.String())
	}
	entry, err := store.Get("default.model")
	if err != nil {
		t.Fatalf("store.Get: %v", err)
	}
	if entry.Source != settings.SourceDefault {
		t.Fatalf("default.model write persisted: %+v", entry)
	}
	if strings.Contains(getConfig(t, s).Body.String(), `data-setting="default.model"`) {
		t.Fatal("config page still renders default.model as an editable field")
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

func getConfig(t *testing.T, s *Server) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/config", nil)
	req.RemoteAddr = loopbackAddr
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func settingBlock(body, key string) string {
	marker := `data-setting="` + key + `"`
	start := strings.Index(body, marker)
	if start == -1 {
		return ""
	}
	end := strings.Index(body[start:], "</form>")
	if end == -1 {
		return body[start:]
	}
	return body[start : start+end]
}

func TestConfigSettingFieldControls(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.Set("add_dirs", "[]"); err != nil {
		t.Fatalf("store.Set: %v", err)
	}
	body := getConfig(t, s).Body.String()
	cases := []struct {
		name string
		key  string
		want []string
	}{
		{name: "bool", key: "fs.advertise", want: []string{`data-ui-switch-input="setting-value-fs-advertise"`, `name="value"`}},
		{name: "enum", key: "log.level", want: []string{`<option value="debug"`, `<option value="info"`}},
		{name: "int", key: "web.max_runs", want: []string{`type="number"`, `min="0"`}},
		{name: "duration", key: "permission.timeout", want: []string{`placeholder="30s, 2m, 1h"`}},
		{name: "list", key: "add_dirs", want: []string{`data-ui-list-editor="true"`, `name="item"`, `data-ui-list-add="true"`, `name="list"`}},
		{name: "effort", key: "default.effort", want: []string{`<option value=""`, `Driver default`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			block := settingBlock(body, tc.key)
			if block == "" {
				t.Fatalf("config page is missing the %s field", tc.key)
			}
			for _, want := range tc.want {
				if !strings.Contains(block, want) {
					t.Fatalf("%s field is missing %q: %s", tc.key, want, block)
				}
			}
		})
	}
}

func TestConfigSettingGroups(t *testing.T) {
	s, _ := newSettingsServer(t)
	body := getConfig(t, s).Body.String()
	for _, m := range regexp.MustCompile(`id="config-group-[^"]*"`).FindAllString(body, -1) {
		t.Logf("PROBE group %s", m)
	}
	for _, m := range regexp.MustCompile(`data-setting="[^"]*"`).FindAllString(body, -1) {
		t.Logf("PROBE setting %s", m)
	}
	for _, want := range []string{
		`id="config-group-run-defaults"`,
		`id="config-group-web-server"`,
		`id="config-group-logging"`,
		"Run defaults",
		"Web server",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("config page is missing %q", want)
		}
	}
	if strings.Contains(body, `id="config-group-driver"`) {
		t.Fatal("config page still renders the removed driver settings group")
	}
	if strings.Contains(body, "Primary Driver") {
		t.Fatal("settings mode still renders the redundant read-only driver input")
	}
}

func TestConfigSettingDriverKeysRemoved(t *testing.T) {
	s, _ := newSettingsServer(t)
	body := getConfig(t, s).Body.String()
	for _, key := range []string{"driver", "driver.command"} {
		if settingBlock(body, key) != "" {
			t.Fatalf("%s field is still rendered on the config page", key)
		}
		if strings.Contains(body, `data-setting="`+key+`"`) {
			t.Fatalf("%s setting is still referenced on the config page", key)
		}
	}
}

func TestConfigSettingFlagPinnedIsDisabled(t *testing.T) {
	dir := t.TempDir()
	base, err := settings.Open(dir)
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := base.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	store, err := base.WithOverlay(map[string]string{"log.level": "debug"})
	if err != nil {
		t.Fatalf("WithOverlay: %v", err)
	}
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
	block := settingBlock(getConfig(t, s).Body.String(), "log.level")
	if block == "" {
		t.Fatal("config page is missing log.level")
	}
	if !strings.Contains(block, "pinned by a command-line flag") {
		t.Fatalf("flag field is missing the pinned note: %s", block)
	}
	if !strings.Contains(block, "disabled") {
		t.Fatalf("flag field is not disabled: %s", block)
	}
}

func TestConfigSettingsListSave(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/settings/add_dirs", url.Values{"list": {"1"}, "item": {"/one", "/two"}}, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("list POST status = %d, want 303", resp.Code)
	}
	items, err := store.List("add_dirs")
	if err != nil {
		t.Fatalf("store.List: %v", err)
	}
	if len(items) != 2 || items[0] != "/one" || items[1] != "/two" {
		t.Fatalf("add_dirs = %v, want [/one /two]", items)
	}
	empty := configForm(t, s, "/config/settings/add_dirs", url.Values{"list": {"1"}}, loopbackAddr)
	if empty.Code != http.StatusSeeOther {
		t.Fatalf("empty list POST status = %d, want 303", empty.Code)
	}
	if items, err = store.List("add_dirs"); err != nil {
		t.Fatalf("store.List: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("add_dirs = %v, want empty", items)
	}
	value, err := store.String("add_dirs")
	if err != nil {
		t.Fatalf("store.String: %v", err)
	}
	if value != "[]" {
		t.Fatalf("add_dirs raw = %q, want []", value)
	}
}

func TestConfigRestartBannerTracksPendingChanges(t *testing.T) {
	s, store := newSettingsServer(t)
	body := getConfig(t, s).Body.String()
	if !strings.Contains(body, `id="restart-banner"`) {
		t.Fatal("config page is missing the restart banner slot")
	}
	if strings.Contains(body, "need a restart") {
		t.Fatal("restart banner is visible with nothing pending")
	}
	saved := configFormHeaders(t, s, "/config/settings/log.level", url.Values{"value": {"debug"}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if saved.Code != http.StatusOK {
		t.Fatalf("save status = %d, want 200", saved.Code)
	}
	savedBody := saved.Body.String()
	if !strings.Contains(savedBody, `hx-swap-oob="true"`) {
		t.Fatalf("save response is missing the OOB banner: %s", savedBody)
	}
	if !strings.Contains(savedBody, "log.level") || !strings.Contains(savedBody, "needs a restart") {
		t.Fatalf("save response banner does not name log.level: %s", savedBody)
	}
	if !strings.Contains(getConfig(t, s).Body.String(), "1 setting changed and needs a restart: log.level") {
		t.Fatal("config page does not report the pending restart")
	}
	reset := configFormHeaders(t, s, "/config/settings/log.level/reset", url.Values{}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if reset.Code != http.StatusOK {
		t.Fatalf("reset status = %d, want 200", reset.Code)
	}
	if strings.Contains(reset.Body.String(), "needs a restart") {
		t.Fatalf("reset response still reports a pending restart: %s", reset.Body.String())
	}
	if entry, err := store.Get("log.level"); err != nil || entry.Source != settings.SourceDefault {
		t.Fatalf("log.level = %+v err=%v, want the default", entry, err)
	}
}

func TestConfigRestartForbiddenForRemoteClient(t *testing.T) {
	called := make(chan struct{}, 1)
	s, _ := newSettingsServerOptions(t, func(o *Options) {
		o.Restart = func() error {
			called <- struct{}{}
			return nil
		}
	})
	resp := configForm(t, s, "/config/restart", url.Values{}, remoteAddr)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("remote restart status = %d, want 403", resp.Code)
	}
	select {
	case <-called:
		t.Fatal("restart ran for a remote client")
	default:
	}
}

func TestConfigRestartUnsupported(t *testing.T) {
	s, _ := newSettingsServer(t)
	resp := configForm(t, s, "/config/restart", url.Values{}, loopbackAddr)
	if resp.Code != http.StatusNotImplemented {
		t.Fatalf("restart without a hook status = %d, want 501", resp.Code)
	}
}

func TestConfigRestartAccepted(t *testing.T) {
	called := make(chan struct{}, 1)
	s, _ := newSettingsServerOptions(t, func(o *Options) {
		o.Restart = func() error {
			called <- struct{}{}
			return nil
		}
	})
	resp := configForm(t, s, "/config/restart", url.Values{}, loopbackAddr)
	if resp.Code != http.StatusAccepted {
		t.Fatalf("restart status = %d, want 202", resp.Code)
	}
	if !strings.Contains(resp.Body.String(), `data-restart-wait="true"`) {
		t.Fatalf("restart response is missing the wait marker: %s", resp.Body.String())
	}
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("the restart hook was not called")
	}
}
