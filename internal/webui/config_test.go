package webui

import (
	"context"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	if resp.Code != http.StatusNotFound {
		t.Fatalf("POST default.model status = %d, want 404: %s", resp.Code, resp.Body.String())
	}
	entry, err := store.Get("default.model")
	if err != nil {
		t.Fatalf("store.Get: %v", err)
	}
	if entry.Value != "" || entry.Source != settings.SourceDefault {
		t.Fatalf("default.model write persisted: %+v", entry)
	}
	if strings.Contains(getConfig(t, s).Body.String(), `data-setting="default.model"`) {
		t.Fatal("config page still renders default.model as an editable field")
	}
}

func TestWorkspaceComposerUsesLiveDefaults(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["deepseek/live"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	body := get(t, s, "/workspace", nil).Body.String()
	if !strings.Contains(body, "deepseek/live") {
		t.Fatal("new-run composer does not use the live primary model")
	}
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["deepseek/next"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	body = get(t, s, "/workspace", nil).Body.String()
	if !strings.Contains(body, "deepseek/next") {
		t.Fatal("new-run composer did not pick up the updated primary model")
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
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-called:
	case <-timer.C:
		t.Fatal("the restart hook was not called")
	}
}

func structuredModelValues() url.Values {
	return url.Values{
		"role.primary":              {"zai/glm-5"},
		"role.scout":                {"ollama-cloud/qwen3", "zai/glm-5"},
		"exclude":                   {"deepseek"},
		"provider.row":              {"p0", "p1"},
		"provider.p0.name":          {"proxy"},
		"provider.p0.baseURL":       {"https://proxy.example/v1"},
		"provider.p0.apiKeyEnv":     {"PROXY_KEY"},
		"provider.p0.jsonSchema":    {"true"},
		"provider.p1.name":          {"spare"},
		"provider.p1.baseURL":       {"https://spare.example/v1"},
		"provider.p1.tools":         {"true"},
		"maxTokens.row":             {"m0"},
		"maxTokens.m0.key":          {"zai/glm-5"},
		"maxTokens.m0.value":        {"128000"},
		"contextWindows.row":        {"c0"},
		"contextWindows.c0.key":     {"zai/glm-5"},
		"contextWindows.c0.value":   {"200000"},
		"skills.mode":               {"lexical"},
		"skills.max":                {"7"},
		"evidence.enabled":          {"false"},
		"evidence.gate":             {"strict"},
		"evidence.coverage":         {"true"},
		"evidence.precise":          {"true"},
		"evidence.maxCheckMs":       {"1500"},
		"evidence.preExecuteChecks": {"true"},
		"shellGuard.mode":           {"off"},
		"fastBreaker.mode":          {"warn"},
		"fastBreaker.redStage":      {"plan"},
		"fastBreaker.autoTune":      {"true"},
		"fastBreaker.yellowTokens":  {"1000"},
		"fastBreaker.redTokens":     {"2000"},
		"fastBreaker.yellowTurns":   {"3"},
		"fastBreaker.redTurns":      {"6"},
		"fastBreaker.spendBudget":   {"9000"},
		// A legacy driver value must stay inert: it is neither rendered nor
		// written back, because every model key names its own provider.
		"driver":  {"api"},
		"presets": {`[{"name":"claude","maxNudges":1}]`},
	}
}

func TestModelDocFromFormBuildsStructuredDoc(t *testing.T) {
	doc, err := modelDocFromForm(nil, structuredModelValues())
	if err != nil {
		t.Fatalf("modelDocFromForm: %v", err)
	}
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		t.Fatalf("modelconfig.Parse: %v\n%s", err, doc)
	}
	scout := cfg.Chain("scout")
	if len(scout) != 2 || scout[0] != "ollama-cloud/qwen3" || scout[1] != "zai/glm-5" {
		t.Fatalf("scout chain = %v", scout)
	}
	if primary := cfg.Chain("primary"); !slices.Equal(primary, []string{"zai/glm-5"}) {
		t.Fatalf("primary chain = %v", primary)
	}
	if len(cfg.ExcludeProviders) != 1 || cfg.ExcludeProviders[0] != "deepseek" {
		t.Fatalf("excludeProviders = %v", cfg.ExcludeProviders)
	}
	proxy, ok := cfg.Providers["proxy"]
	if !ok {
		t.Fatalf("proxy provider missing: %v", cfg.Providers)
	}
	if proxy.BaseURL != "https://proxy.example/v1" || proxy.APIKeyEnv != "PROXY_KEY" || !proxy.SupportsJSONSchema() || proxy.SupportsTools() {
		t.Fatalf("proxy provider = %+v", proxy)
	}
	spare, ok := cfg.Providers["spare"]
	if !ok || !spare.SupportsTools() {
		t.Fatalf("spare provider = %+v ok=%v", spare, ok)
	}
	if cfg.MaxTokensFor("zai/glm-5") != 128000 {
		t.Fatalf("maxTokens = %v", cfg.MaxTokens)
	}
	if cfg.ContextWindowFor("zai/glm-5") != 200000 {
		t.Fatalf("contextWindows = %v", cfg.ContextWindows)
	}
	if cfg.Skills == nil || cfg.Skills.Mode != "lexical" || cfg.Skills.Max != 7 {
		t.Fatalf("skills = %+v", cfg.Skills)
	}
	if cfg.Evidence == nil || cfg.Evidence.Enabled == nil || *cfg.Evidence.Enabled {
		t.Fatalf("evidence.enabled = %+v", cfg.Evidence)
	}
	if cfg.Evidence.Gate != "strict" || !cfg.Evidence.Coverage || !cfg.Evidence.Precise || cfg.Evidence.MaxCheckMS != 1500 {
		t.Fatalf("evidence = %+v", cfg.Evidence)
	}
	if cfg.ShellGuard == nil || cfg.ShellGuard.Mode != "off" {
		t.Fatalf("shellGuard = %+v", cfg.ShellGuard)
	}
	if cfg.FastBreaker == nil || cfg.FastBreaker.Mode != "warn" || cfg.FastBreaker.RedStage != "plan" || !cfg.FastBreaker.AutoTune {
		t.Fatalf("fastBreaker = %+v", cfg.FastBreaker)
	}
	if cfg.FastBreaker.YellowTokens != 1000 || cfg.FastBreaker.RedTokens != 2000 || cfg.FastBreaker.YellowTurns != 3 || cfg.FastBreaker.RedTurns != 6 || cfg.FastBreaker.SpendBudget != 9000 {
		t.Fatalf("fastBreaker numbers = %+v", cfg.FastBreaker)
	}
	if len(cfg.Presets) != 1 || cfg.Presets[0].Name != "claude" {
		t.Fatalf("presets = %+v", cfg.Presets)
	}
}

func TestModelDocFromFormOmitsEmptyValues(t *testing.T) {
	base := []byte(`{"preferences":["zai/glm-5"],"maxTokens":{"zai/glm-5":100},"driver":"api","roles":{"primary":["zai/glm-5"]}}`)
	doc, err := modelDocFromForm(base, url.Values{})
	if err != nil {
		t.Fatalf("modelDocFromForm: %v", err)
	}
	if strings.TrimSpace(string(doc)) != "{}" {
		t.Fatalf("doc = %s, want {}", doc)
	}
}

func TestModelDocFromFormRejectsUnknownTopLevelKeys(t *testing.T) {
	base := []byte(`{"future":{"mode":"on"}}`)
	doc, err := modelDocFromForm(base, url.Values{"driver": {"api"}})
	if err == nil {
		t.Fatalf("unparseable base accepted: %s", doc)
	}
}

func TestModelDocFromFormRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		form  url.Values
		field string
	}{
		{name: "presets", form: url.Values{"presets": {"[oops"}}, field: "presets"},
		{name: "max tokens", form: url.Values{"maxTokens.row": {"m0"}, "maxTokens.m0.key": {"zai/glm-5"}, "maxTokens.m0.value": {"abc"}}, field: "maxTokens.zai/glm-5"},
		{name: "context windows", form: url.Values{"contextWindows.row": {"c0"}, "contextWindows.c0.key": {"zai/glm-5"}, "contextWindows.c0.value": {"big"}}, field: "contextWindows.zai/glm-5"},
		{name: "skills max", form: url.Values{"skills.max": {"many"}}, field: "skills.max"},
		{name: "evidence max", form: url.Values{"evidence.maxCheckMs": {"fast"}}, field: "evidence.maxCheckMs"},
		{name: "fast breaker", form: url.Values{"fastBreaker.yellowTokens": {"lots"}}, field: "fastBreaker.yellowTokens"},
		{name: "fast spend budget", form: url.Values{"fastBreaker.spendBudget": {"lots"}}, field: "fastBreaker.spendBudget"},
		{name: "provider without name", form: url.Values{"provider.row": {"p0"}, "provider.p0.baseURL": {"https://x.example"}}, field: "providers"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := modelDocFromForm(nil, tc.form)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("error = %q, want it to name %q", err, tc.field)
			}
		})
	}
}

func TestModelDocFromFormExcludeStillValidated(t *testing.T) {
	doc, err := modelDocFromForm(nil, url.Values{"exclude": {"bad/provider"}})
	if err != nil {
		t.Fatalf("modelDocFromForm: %v", err)
	}
	if _, err := spec.ParseModelConfig(doc, nil); err == nil {
		t.Fatalf("invalid exclude provider accepted: %s", doc)
	}
}

func TestConfigModelFormFromDocRoundTrips(t *testing.T) {
	doc, err := modelDocFromForm(nil, structuredModelValues())
	if err != nil {
		t.Fatalf("modelDocFromForm: %v", err)
	}
	form := modelFormFromDoc(doc)
	if form.Error != "" {
		t.Fatalf("form error = %q", form.Error)
	}
	if len(form.Providers) != 2 || form.Providers[0].Name != "proxy" || !form.Providers[0].JSONSchema {
		t.Fatalf("providers = %+v", form.Providers)
	}
	if form.SkillsMode != "lexical" || form.SkillsMax != "7" {
		t.Fatalf("skills = %q/%q", form.SkillsMode, form.SkillsMax)
	}
	// The legacy driver field is gone: every model key names its own provider,
	// so the form never carries a driver value back into the document.
	if form.PresetsJSON == "" {
		t.Fatalf("presets = %q", form.PresetsJSON)
	}
	again, err := modelDocFromForm([]byte(form.RawDoc), formValuesFromForm(form))
	if err != nil {
		t.Fatalf("modelDocFromForm round trip: %v", err)
	}
	if strings.TrimSpace(string(again)) != strings.TrimSpace(string(doc)) {
		t.Fatalf("round trip doc mismatch:\n%s\n%s", again, doc)
	}
}

func formValuesFromForm(form views.ConfigModelForm) url.Values {
	values := url.Values{}
	for _, chain := range form.Roles {
		for _, item := range chain.Chain {
			values.Add("role."+chain.Name, item)
		}
	}
	for _, toggle := range form.Exclude {
		if toggle.Excluded {
			values.Add("exclude", toggle.Name)
		}
	}
	for _, row := range form.Providers {
		values.Add("provider.row", row.Token)
		values.Set("provider."+row.Token+".name", row.Name)
		values.Set("provider."+row.Token+".baseURL", row.BaseURL)
		values.Set("provider."+row.Token+".apiKeyEnv", row.APIKeyEnv)
		if row.JSONSchema {
			values.Set("provider."+row.Token+".jsonSchema", "true")
		}
		if row.Tools {
			values.Set("provider."+row.Token+".tools", "true")
		}
	}
	for _, prefix := range []string{"maxTokens", "contextWindows"} {
		rows := form.MaxTokens
		if prefix == "contextWindows" {
			rows = form.ContextWindows
		}
		for _, row := range rows {
			values.Add(prefix+".row", row.Token)
			values.Set(prefix+"."+row.Token+".key", row.Key)
			values.Set(prefix+"."+row.Token+".value", row.Value)
		}
	}
	values.Set("skills.mode", form.SkillsMode)
	values.Set("skills.max", form.SkillsMax)
	values.Set("evidence.enabled", form.EvidenceEnabled)
	values.Set("evidence.gate", form.EvidenceGate)
	if form.EvidenceCoverage {
		values.Set("evidence.coverage", "true")
	}
	if form.EvidencePrecise {
		values.Set("evidence.precise", "true")
	}
	values.Set("evidence.maxCheckMs", form.EvidenceMaxCheck)
	values.Set("evidence.preExecuteChecks", form.EvidencePreExec)
	values.Set("shellGuard.mode", form.ShellGuardMode)
	values.Set("fastBreaker.mode", form.FastMode)
	values.Set("fastBreaker.redStage", form.FastRedStage)
	if form.FastAutoTune {
		values.Set("fastBreaker.autoTune", "true")
	}
	values.Set("fastBreaker.yellowTokens", form.FastYellowTokens)
	values.Set("fastBreaker.redTokens", form.FastRedTokens)
	values.Set("fastBreaker.yellowTurns", form.FastYellowTurns)
	values.Set("fastBreaker.redTurns", form.FastRedTurns)
	values.Set("fastBreaker.spendBudget", form.FastSpendBudget)
	values.Set("presets", form.PresetsJSON)
	return values
}

func modelSection(body string) string {
	start := strings.Index(body, `id="model-config"`)
	if start == -1 {
		return ""
	}
	end := strings.Index(body[start:], "</form>")
	if end == -1 {
		return body[start:]
	}
	return body[start : start+end]
}

func TestConfigModelsStructuredSavePersists(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configFormHeaders(t, s, "/config/models", structuredModelValues(), loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("structured save status = %d, want 200: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Saved.", `value="zai/glm-5"`, `name="provider.p0.tools"`, `data-ui-list-up="true"`, `hx-swap-oob="true"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("save response is missing %q", want)
		}
	}
	if strings.Contains(body, `id="model-doc"`) {
		t.Fatal("save response still renders the raw JSON textarea")
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("primary = %v", got)
	}
	proxy, ok := cfg.Providers["proxy"]
	if !ok || !proxy.SupportsJSONSchema() {
		t.Fatalf("providers = %+v", cfg.Providers)
	}
	if cfg.MaxTokensFor("zai/glm-5") != 128000 {
		t.Fatalf("cfg = %+v", cfg)
	}
	page := getConfig(t, s).Body.String()
	section := modelSection(page)
	if section == "" {
		t.Fatal("config page is missing the model form")
	}
	for _, want := range []string{`id="model-config-routing"`, `id="model-config-providers"`, `id="model-config-limits"`, `id="model-config-behavior"`, `id="model-config-advanced"`, `value="proxy"`} {
		if !strings.Contains(section, want) {
			t.Fatalf("model section is missing %q", want)
		}
	}
}

func TestConfigModelsStructuredErrorKeepsValues(t *testing.T) {
	s, store := newSettingsServer(t)
	form := structuredModelValues()
	form.Set("maxTokens.m0.value", "abc")
	resp := configFormHeaders(t, s, "/config/models", form, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"must be an integer", `value="zai/glm-5"`, `value="abc"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("error response is missing %q", want)
		}
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("invalid submission persisted: %s", doc)
	}
}

func TestConfigModelsReadOnlyClientGetsDisabledForm(t *testing.T) {
	s, _ := newSettingsServer(t)
	body := get(t, s, "/config", nil).Body.String()
	section := modelSection(body)
	if section == "" {
		t.Fatal("config page is missing the model form for a read-only client")
	}
	if !strings.Contains(section, "disabled") {
		t.Fatalf("read-only model form has no disabled inputs: %s", section)
	}
	if strings.Contains(section, "Save Model Config") {
		t.Fatal("read-only model form still offers a Save button")
	}
	if !strings.Contains(section, "Read-only for this client.") {
		t.Fatal("read-only model form is missing the read-only note")
	}
}

// TestConfigModelSaveIgnoresLegacyDriverRestart pins that the removed model
// driver no longer takes part in restart bookkeeping: the restart banner slot
// is still swapped out of band, but a save (even one posting the legacy
// `driver` field, or clearing it) never reports a pending restart.
func TestConfigModelSaveIgnoresLegacyDriverRestart(t *testing.T) {
	s, _ := newSettingsServer(t)
	for _, form := range []url.Values{
		{"driver": {"api"}},
		{"driver": {""}},
		structuredModelValues(),
	} {
		resp := configFormHeaders(t, s, "/config/models", form, loopbackAddr, map[string]string{"HX-Request": "true"})
		if resp.Code != http.StatusOK {
			t.Fatalf("save status = %d, want 200: %s", resp.Code, resp.Body.String())
		}
		body := resp.Body.String()
		if !strings.Contains(body, `id="restart-banner"`) || !strings.Contains(body, `hx-swap-oob="true"`) {
			t.Fatalf("save response is missing the OOB restart banner: %s", body)
		}
		for _, unwanted := range []string{"models.driver", "needs a restart"} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("save response still reports %q after removing the driver: %s", unwanted, body)
			}
		}
	}
	page := getConfig(t, s).Body.String()
	if !strings.Contains(page, `id="restart-banner" hidden`) {
		t.Fatal("config page does not render an empty restart banner")
	}
	if strings.Contains(page, "models.driver") {
		t.Fatal("config page still reports a pending models.driver restart")
	}
}

func TestConfigEffortOptionsKeepsStoredValue(t *testing.T) {
	selected := ""
	for _, option := range views.ConfigEffortOptions("max") {
		if option.Selected {
			selected = option.Value
		}
	}
	if selected != "max" {
		t.Fatalf("selected effort option = %q, want max", selected)
	}
}

func TestConfigSettingBoolSwitchShowsState(t *testing.T) {
	s, _ := newSettingsServer(t)
	block := settingBlock(getConfig(t, s).Body.String(), "fs.advertise")
	if block == "" {
		t.Fatal("config page is missing the fs.advertise field")
	}
	if strings.Contains(block, ">Advertise filesystem tools</span>") {
		t.Fatalf("bool field repeats its label in the switch title: %s", block)
	}
	if !strings.Contains(block, `data-ui-switch-state="true"`) {
		t.Fatalf("bool field is missing the switch state text: %s", block)
	}
}

func TestConfigSwitchDescription(t *testing.T) {
	if got := views.ConfigSwitchDescription(views.ConfigEntry{Value: "true"}); got != "Enabled" {
		t.Fatalf("description = %q, want Enabled", got)
	}
	if got := views.ConfigSwitchDescription(views.ConfigEntry{Value: "false"}); got != "Disabled" {
		t.Fatalf("description = %q, want Disabled", got)
	}
}

func invalidModelDoc() []byte {
	return []byte(`{"excludeProviders":["bad/provider"]}`)
}

func TestModelFormFromDocInvalidDocEntersRawMode(t *testing.T) {
	form := modelFormFromDoc(invalidModelDoc())
	if !form.RawMode {
		t.Fatal("invalid doc did not switch the form to raw mode")
	}
	if form.Error == "" {
		t.Fatal("invalid doc did not report an error")
	}
	if !strings.Contains(form.RawDoc, "bad/provider") {
		t.Fatalf("raw doc = %q", form.RawDoc)
	}
	if len(form.Providers) != 0 || len(form.MaxTokens) != 0 {
		t.Fatalf("raw mode form carries structured values: %+v", form)
	}
}

func TestModelDocFromFormRejectsInvalidBase(t *testing.T) {
	doc, err := modelDocFromForm(invalidModelDoc(), url.Values{"driver": {"api"}})
	if err == nil {
		t.Fatalf("invalid base accepted: %s", doc)
	}
	if !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("error = %q, want it to explain the invalid base", err)
	}
}

func TestModelDocFromFormAcceptsEmptyBase(t *testing.T) {
	for _, base := range [][]byte{nil, []byte(""), []byte("  "), []byte("null"), []byte("{}")} {
		if _, err := modelDocFromForm(base, url.Values{"driver": {"api"}}); err != nil {
			t.Fatalf("base %q rejected: %v", base, err)
		}
	}
}

func renderModelSection(t *testing.T, form views.ConfigModelForm) string {
	t.Helper()
	var out strings.Builder
	if err := views.ConfigModelSection(form).Render(context.Background(), &out); err != nil {
		t.Fatalf("render model section: %v", err)
	}
	return out.String()
}

func TestConfigModelSectionRawModeRendersRecoveryEditor(t *testing.T) {
	form := modelFormFromDoc(invalidModelDoc())
	form.Writable = true
	body := renderModelSection(t, form)
	for _, want := range []string{`name="doc"`, `id="model-doc-raw"`, "Fix the JSON below", "Save Model Config"} {
		if !strings.Contains(body, want) {
			t.Fatalf("raw mode section is missing %q: %s", want, body)
		}
	}
	for _, unwanted := range []string{`name="role.primary"`, `id="model-config-routing"`, `id="model-config-advanced"`, `name="driver"`} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("raw mode section still renders %q", unwanted)
		}
	}
	if !strings.Contains(body, "bad/provider") {
		t.Fatal("raw mode section does not carry the stored doc")
	}
}

func TestConfigModelSectionRawModeReadOnlyShowsPre(t *testing.T) {
	form := modelFormFromDoc(invalidModelDoc())
	form.Writable = false
	body := renderModelSection(t, form)
	if !strings.Contains(body, `<pre`) || !strings.Contains(body, "bad/provider") {
		t.Fatalf("read-only raw section does not render the doc: %s", body)
	}
	if strings.Contains(body, `name="doc"`) {
		t.Fatal("read-only raw section renders an editable textarea")
	}
	if !strings.Contains(body, "Read-only for this client.") {
		t.Fatal("read-only raw section is missing the read-only note")
	}
}

func TestConfigModelsRawSaveRejectsInvalidDoc(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configFormHeaders(t, s, "/config/models", url.Values{"doc": {string(invalidModelDoc())}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{`name="doc"`, `id="model-doc-raw"`, "bad/provider"} {
		if !strings.Contains(body, want) {
			t.Fatalf("failed raw save is missing %q: %s", want, body)
		}
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("invalid raw doc persisted: %s", doc)
	}
}

// TestConfigModelsTenantRejectsACPProvider pins the SaaS escape hatch: a
// tenant account must not be able to register an acp provider, because an acp
// provider names a local command to spawn. The raw JSON editor is the only
// surface that can express kind/command, so that is the path exercised here.
// The same document is accepted for the operator running the server.
func TestConfigModelsTenantRejectsACPProvider(t *testing.T) {
	acpDoc := `{"providers":{"acp-proxy":{"kind":"acp","command":"my-agent"}},"roles":{"primary":["acp-proxy/default"]}}`

	tenantServer, tenantStore, _ := newTenantServer(t, nil)
	rejected := configFormHeaders(t, tenantServer, "/config/models", url.Values{"doc": {acpDoc}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if rejected.Code != http.StatusUnprocessableEntity {
		t.Fatalf("tenant acp save status = %d, want 422: %s", rejected.Code, rejected.Body.String())
	}
	body := rejected.Body.String()
	for _, want := range []string{"providers.acp-proxy", "acp providers are disabled in multi-tenant mode"} {
		if !strings.Contains(body, want) {
			t.Fatalf("tenant acp rejection is missing %q", want)
		}
	}
	doc, err := tenantStore.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("tenant acp provider was persisted: %s", doc)
	}

	operator, operatorStore := newSettingsServer(t)
	accepted := configFormHeaders(t, operator, "/config/models", url.Values{"doc": {acpDoc}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if accepted.Code != http.StatusOK {
		t.Fatalf("operator acp save status = %d, want 200: %s", accepted.Code, accepted.Body.String())
	}
	cfg, err := operatorStore.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	provider, ok := cfg.Providers["acp-proxy"]
	if !ok {
		t.Fatalf("operator acp provider missing: %+v", cfg.Providers)
	}
	if provider.TransportKind() != spec.ProviderKindACP || provider.Command != "my-agent" {
		t.Fatalf("operator acp provider = %+v, want kind acp with command my-agent", provider)
	}
}

func TestConfigModelsRawSaveRepairsConfig(t *testing.T) {
	s, store := newSettingsServer(t)
	repaired := `{"preferences":["zai/glm-5"],"driver":"api"}`
	resp := configFormHeaders(t, s, "/config/models", url.Values{"doc": {repaired}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Saved.", `name="role.primary"`, `value="zai/glm-5"`, `id="model-config-routing"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("repaired save is missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, `id="model-doc-raw"`) {
		t.Fatal("repaired save still renders the raw editor")
	}
	if _, err := store.ModelConfig(); err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
}

const assignmentLegacyDoc = `{"driver":"api","preferences":["zai/glm-5"],"router":{"mode":"on"},"decider":"legacy","stages":{"plan":["zai/glm-5"]},"roles":{"reviewer":["zai/glm-5"]}}`

func assignmentServer(t *testing.T) (*Server, *settings.Store) {
	t.Helper()
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(assignmentLegacyDoc)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.SetSecret(settings.ProviderSecretName("zai"), "zai-test-key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	return s, store
}

func assignmentValues(lists map[string][]string) url.Values {
	values := url.Values{}
	for _, name := range views.AssignmentSlotNames() {
		for _, key := range lists[name] {
			values.Add("slot."+name, key)
		}
	}
	return values
}

func assignmentKeys(body, slot string) []string {
	marker := `name="slot.` + slot + `" value="`
	keys := []string{}
	for _, part := range strings.Split(body, marker)[1:] {
		end := strings.Index(part, `"`)
		if end == -1 {
			continue
		}
		keys = append(keys, part[:end])
	}
	return keys
}

func TestConfigAssignmentsEditRoundTrips(t *testing.T) {
	s, store := assignmentServer(t)
	values := assignmentValues(map[string][]string{"reviewer": {"zai/glm-5", "ollama-cloud/qwen3"}})

	down := configFormHeaders(t, s, "/config/models/assignments/edit?slot=reviewer&op=down&index=0", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if down.Code != http.StatusOK {
		t.Fatalf("down status = %d: %s", down.Code, down.Body.String())
	}
	if got := assignmentKeys(down.Body.String(), "reviewer"); !slices.Equal(got, []string{"ollama-cloud/qwen3", "zai/glm-5"}) {
		t.Fatalf("down order = %v", got)
	}
	if !strings.Contains(down.Body.String(), "Unsaved changes") {
		t.Fatal("the edited card does not report unsaved changes")
	}

	up := configFormHeaders(t, s, "/config/models/assignments/edit?slot=reviewer&op=up&index=1", assignmentValues(map[string][]string{"reviewer": {"ollama-cloud/qwen3", "zai/glm-5"}}), loopbackAddr, map[string]string{"HX-Request": "true"})
	if got := assignmentKeys(up.Body.String(), "reviewer"); !slices.Equal(got, []string{"zai/glm-5", "ollama-cloud/qwen3"}) {
		t.Fatalf("up order = %v", got)
	}

	addValues := assignmentValues(map[string][]string{"reviewer": {"zai/glm-5"}})
	addValues.Set("add.reviewer", "zai/glm-4")
	add := configFormHeaders(t, s, "/config/models/assignments/edit?slot=reviewer&op=add", addValues, loopbackAddr, map[string]string{"HX-Request": "true"})
	if got := assignmentKeys(add.Body.String(), "reviewer"); !slices.Equal(got, []string{"zai/glm-5", "zai/glm-4"}) {
		t.Fatalf("add order = %v", got)
	}

	duplicate := configFormHeaders(t, s, "/config/models/assignments/edit?slot=reviewer&op=add", addValues, loopbackAddr, map[string]string{"HX-Request": "true"})
	if got := assignmentKeys(duplicate.Body.String(), "reviewer"); len(got) != 2 {
		t.Fatalf("duplicate add order = %v", got)
	}

	remove := configFormHeaders(t, s, "/config/models/assignments/edit?slot=reviewer&op=remove&index=1", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if got := assignmentKeys(remove.Body.String(), "reviewer"); !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("remove order = %v", got)
	}

	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Reviewer); !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("an unsaved edit reached the reviewer pool: %v", got)
	}
}

func TestConfigAssignmentsEditRejectsUnknownSlot(t *testing.T) {
	s, _ := assignmentServer(t)
	values := url.Values{"slot.mystery": {"zai/glm-5"}}
	resp := configForm(t, s, "/config/models/assignments/edit?slot=mystery&op=up&index=0", values, loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "unknown assignment slot") {
		t.Fatalf("response is missing the slot error: %s", resp.Body.String())
	}
}

func TestConfigAssignmentsSaveWritesRolesAndStripsLegacyKeys(t *testing.T) {
	s, store := assignmentServer(t)
	values := assignmentValues(map[string][]string{
		"scout":    {"zai/glm-5", "ollama-cloud/qwen3"},
		"primary":  {"ollama-cloud/qwen3", "zai/glm-5"},
		"reviewer": {"zai/glm-5"},
	})
	resp := configFormHeaders(t, s, "/config/models/assignments", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Saved the model assignments.", "Saved", `hx-swap-oob="beforeend:#toasts"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("save response is missing %q: %s", want, body)
		}
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Scout); !slices.Equal(got, []string{"zai/glm-5", "ollama-cloud/qwen3"}) {
		t.Fatalf("scout pool = %v", got)
	}
	if got := cfg.Chain(spec.Implementer); len(got) != 0 {
		t.Fatalf("implementer pool was not cleared: %v", got)
	}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"ollama-cloud/qwen3", "zai/glm-5"}) {
		t.Fatalf("primary chain = %v", got)
	}
	if got := cfg.Chain(spec.Reviewer); !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("reviewer chain = %v", got)
	}
	if got := cfg.Chain(spec.Compactor); len(got) != 0 {
		t.Fatalf("compactor pool was not cleared: %v", got)
	}
	if got := cfg.Chain(spec.Classifier); len(got) != 0 {
		t.Fatalf("classifier pool was not cleared: %v", got)
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	for _, legacy := range []string{"stages", "preferences", "router", "decider"} {
		if strings.Contains(string(doc), legacy) {
			t.Fatalf("the saved doc still holds %q: %s", legacy, doc)
		}
	}
	page := getConfig(t, s).Body.String()
	for _, want := range []string{`name="slot.scout" value="zai/glm-5"`, `name="slot.scout" value="ollama-cloud/qwen3"`, `name="slot.primary" value="ollama-cloud/qwen3"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("config page is missing %q", want)
		}
	}
}

func TestConfigAssignmentsSaveRejectsSlotWithoutRunnableModel(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	resp := configForm(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"scout": {"ollama-cloud/qwen3"}}), loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Scout", "none of these models can run", "no API key"} {
		if !strings.Contains(body, want) {
			t.Fatalf("rejection is missing %q: %s", want, body)
		}
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Scout); len(got) != 0 {
		t.Fatalf("rejected save wrote the scout pool: %v", got)
	}
}

func TestConfigAssignmentsSaveAcceptsMixedReviewerPool(t *testing.T) {
	s, store := assignmentServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"acp"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	values := assignmentValues(map[string][]string{"reviewer": {"zai/glm-5", "antigravity/x"}})
	resp := configFormHeaders(t, s, "/config/models/assignments", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "Saved the model assignments.") {
		t.Fatalf("save response is missing the confirmation: %s", resp.Body.String())
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Reviewer); !slices.Equal(got, []string{"zai/glm-5", "antigravity/x"}) {
		t.Fatalf("reviewer pool = %v", got)
	}
}

func TestConfigAssignmentsSaveAcceptsAgyWorkerRoleUnderAPIDriver(t *testing.T) {
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.AgyModels = stubAgyModels{err: fmt.Errorf("agy: boom")}
	})
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	values := assignmentValues(map[string][]string{"reviewer": {"antigravity/gemini-3-pro"}})
	resp := configFormHeaders(t, s, "/config/models/assignments", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Saved the model assignments.", "run time", "checked by the agy CLI at run time"} {
		if !strings.Contains(body, want) {
			t.Fatalf("save response is missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "not runnable") {
		t.Fatalf("the agy worker model is flagged as an error: %s", body)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Reviewer); !slices.Equal(got, []string{"antigravity/gemini-3-pro"}) {
		t.Fatalf("reviewer chain = %v", got)
	}
}

func TestConfigAssignmentsSaveRejectsAgyModelInNonAntigravityPool(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	resp := configForm(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"scout": {"antigravity/gemini-3-pro"}}), loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Scout", "antigravity/gemini-3-pro", "antigravity models are not allowed for scout"} {
		if !strings.Contains(body, want) {
			t.Fatalf("rejection is missing %q: %s", want, body)
		}
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Scout); len(got) != 0 {
		t.Fatalf("rejected save wrote the scout pool: %v", got)
	}
}

func TestConfigAssignmentsCardHasNoLegacyDefaultModelNote(t *testing.T) {
	s, store := assignmentServer(t)
	body := getConfig(t, s).Body.String()
	if strings.Contains(body, "A legacy default model") {
		t.Fatal("the assignment card still renders the legacy default model note")
	}
	if strings.Contains(body, `data-setting="default.model"`) {
		t.Fatal("config page still renders default.model as an editable field")
	}
	resp := configFormHeaders(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"scout": {"zai/glm-5"}}), loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if strings.Contains(string(doc), `"stages"`) {
		t.Fatalf("the saved doc still holds the legacy stages key: %s", doc)
	}
}

func TestConfigAssignmentsHTMXRejectionSwapsCard(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	resp := configFormHeaders(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"scout": {"ollama-cloud/qwen3"}}), loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("htmx rejection status = %d, want 200: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "none of these models can run") {
		t.Fatalf("htmx rejection is missing the inline error: %s", resp.Body.String())
	}
}

func TestConfigPageRendersAssignmentCardWithReasons(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api","roles":{"scout":["ollama-cloud/qwen3"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	body := getConfig(t, s).Body.String()
	for _, want := range []string{`id="model-assignments"`, "Model assignments", "Scout (research)", "ollama-cloud/qwen3", "not runnable", "no API key", "Classifier (scope check)", "Primary"} {
		if !strings.Contains(body, want) {
			t.Fatalf("config page is missing %q", want)
		}
	}
	if strings.Contains(body, `name="pref"`) {
		t.Fatal("config page still renders the legacy preferences editor")
	}
}

func TestProviderQuickSavePrependsPrimaryWithoutLegacyWrites(t *testing.T) {
	s := quickTestOperatorServer(t)
	if err := s.opts.Settings.SetModelConfig([]byte(`{"roles":{"primary":["zai/glm-5"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	rec := quickTestSave(t, s, url.Values{"preset": {"openai"}, "key": {quickTestKey}, "model": {"gpt-5"}, "default": {"true"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	cfg := quickTestModelConfig(t, s)
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"openai/gpt-5", "zai/glm-5"}) {
		t.Fatalf("primary = %v", got)
	}
	doc, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if strings.Contains(string(doc), "preferences") {
		t.Fatalf("the quick card wrote preferences: %s", doc)
	}
	entry, err := s.opts.Settings.Get("default.model")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if entry.Value != "" || entry.Source != settings.SourceDefault {
		t.Fatalf("the quick card wrote default.model = %+v", entry)
	}
}

func seedCachedModels(s *Server, models ...core.Model) {
	s.modelsMu.Lock()
	s.models = models
	s.modelsLoaded = true
	s.modelsAt = s.now()
	s.modelsMu.Unlock()
}

func TestModelOptionsAntigravityNoDuplicates(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"agy","roles":{"primary":["antigravity/a"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.SetSecret(settings.ProviderSecretName("zai"), "zai-test-key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	seedCachedModels(s, core.Model{ID: "a", Name: "Alpha"}, core.Model{ID: "b", Name: "Beta"})
	options := s.modelOptions(t.Context())
	values := make([]string, 0, len(options))
	for _, option := range options {
		values = append(values, option.ID)
	}
	if !slices.Equal(values, []string{"antigravity/a", "antigravity/b"}) {
		t.Fatalf("model options = %v, want [antigravity/a antigravity/b]", values)
	}
	for _, option := range options {
		if option.ID == "antigravity/a" && option.Name != "Alpha" {
			t.Fatalf("option antigravity/a name = %q", option.Name)
		}
	}
}

func TestModelOptionsIncludeAntigravityModels(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api","roles":{"primary":["antigravity/a"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	seedCachedModels(s, core.Model{ID: "a", Name: "Alpha"}, core.Model{ID: "b", Name: "Beta"})
	options := s.modelOptions(t.Context())
	values := make([]string, 0, len(options))
	for _, option := range options {
		values = append(values, option.ID)
	}
	for _, want := range []string{"antigravity/a", "antigravity/b"} {
		if !slices.Contains(values, want) {
			t.Fatalf("model options are missing %q: %v", want, values)
		}
	}
}

func TestAssignmentCatalogLabelsNeverRepeatTheKey(t *testing.T) {
	s, store := assignmentServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api","roles":{"scout":["zai/glm-5"],"reviewer":["antigravity/x"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	cat := s.assignmentCatalog(t.Context())
	if len(cat.entries) == 0 {
		t.Fatal("the catalog is empty")
	}
	labels := map[string]string{}
	for _, entry := range cat.entries {
		if strings.Contains(entry.Label, entry.Key) {
			t.Fatalf("the label %q repeats the key %q", entry.Label, entry.Key)
		}
		labels[entry.Key] = entry.Label
	}
	if got := labels["zai/glm-5"]; got != "Z.ai · glm-5" {
		t.Fatalf("zai label = %q", got)
	}
	if got := labels["antigravity/x"]; got != "Antigravity · x" {
		t.Fatalf("antigravity label = %q", got)
	}
}

func seedListingProvider(t *testing.T, store *settings.Store, baseURL, name string) {
	t.Helper()
	doc := fmt.Sprintf(`{"driver":"api","providers":{%q:{"baseURL":%q}}}`, name, baseURL)
	if err := store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.SetSecret(settings.ProviderSecretName(name), "fake-key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
}

func listingServer(t *testing.T, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"m2"},{"id":"m1"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAssignmentCatalogListsProviderModels(t *testing.T) {
	var hits atomic.Int64
	fake := listingServer(t, &hits)
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.ProviderModels = llm.NewProviderLister()
	})
	seedListingProvider(t, store, fake.URL, "fake")
	cat := s.assignmentCatalog(t.Context())
	entries := map[string]views.AssignmentModel{}
	for _, entry := range cat.entries {
		entries[entry.Key] = entry
	}
	for _, key := range []string{"fake/m1", "fake/m2"} {
		if _, ok := entries[key]; !ok {
			t.Fatalf("the catalog is missing %q: %+v", key, cat.entries)
		}
		if ok, reason := cat.runnable(key, spec.Primary); !ok {
			t.Fatalf("%q is not runnable: %s", key, reason)
		}
	}
	values := make([]string, 0, len(cat.entries))
	for _, option := range s.modelOptions(t.Context()) {
		values = append(values, option.ID)
	}
	for _, key := range []string{"fake/m1", "fake/m2"} {
		if !slices.Contains(values, key) {
			t.Fatalf("model options are missing %q: %v", key, values)
		}
	}
	if len(cat.listings) != 1 || cat.listings[0].Provider != "fake" || len(cat.listings[0].Models) != 2 {
		t.Fatalf("listings = %+v", cat.listings)
	}
	body := getConfig(t, s).Body.String()
	if !strings.Contains(body, "Fake · 2 models") {
		t.Fatalf("the assignment card is missing the listing note: %s", body)
	}
}

func TestAssignmentSaveInvalidatesProviderListings(t *testing.T) {
	var hits atomic.Int64
	fake := listingServer(t, &hits)
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.ProviderModels = llm.NewProviderLister()
	})
	seedListingProvider(t, store, fake.URL, "fake")
	if body := getConfig(t, s).Body.String(); !strings.Contains(body, "Fake · 2 models") {
		t.Fatalf("the first render is missing the listing note: %s", body)
	}
	values := assignmentValues(map[string][]string{"scout": {"fake/m1"}})
	resp := configForm(t, s, "/config/models/assignments", values, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	getConfig(t, s)
	if got := hits.Load(); got != 2 {
		t.Fatalf("provider requests = %d, want a refetch after the save", got)
	}
}

func TestAssignmentCatalogWithoutAListerMakesNoRequests(t *testing.T) {
	var hits atomic.Int64
	fake := listingServer(t, &hits)
	s, store := newSettingsServer(t)
	seedListingProvider(t, store, fake.URL, "fake")
	_ = s.assignmentCatalog(t.Context())
	_ = s.modelOptions(t.Context())
	_ = getConfig(t, s)
	if got := hits.Load(); got != 0 {
		t.Fatalf("provider requests = %d, want 0 without a lister", got)
	}
}

type stubAgyModels struct {
	models []spec.Model
	err    error
	hits   *atomic.Int64
}

func (s stubAgyModels) Models(context.Context) ([]spec.Model, error) {
	if s.hits != nil {
		s.hits.Add(1)
	}
	return s.models, s.err
}

func TestAssignmentCatalogChecksAgyModelsUnderAPIDriver(t *testing.T) {
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.AgyModels = stubAgyModels{models: []spec.Model{{Provider: "antigravity", ID: "x", Name: "X"}}}
	})
	seedListingProvider(t, store, "http://127.0.0.1:1", "fake")
	cat := s.assignmentCatalog(t.Context())
	if ok, reason := cat.runnable("antigravity/x", spec.Primary); !ok {
		t.Fatalf("antigravity/x is not runnable: %s", reason)
	}
	if ok, reason := cat.runnable("antigravity/z", spec.Primary); ok || reason != "the agy CLI does not list this model" {
		t.Fatalf("antigravity/z = (%v, %q)", ok, reason)
	}
	if ok, reason := cat.runnable("antigravity/x", spec.Scout); ok || reason != "antigravity models are not allowed for scout" {
		t.Fatalf("scout antigravity/x = (%v, %q)", ok, reason)
	}
	keys := make([]string, 0, len(cat.entries))
	for _, entry := range cat.entries {
		keys = append(keys, entry.Key)
	}
	if !slices.Contains(keys, "antigravity/x") {
		t.Fatalf("the catalog is missing antigravity/x: %v", keys)
	}
}

func TestAssignmentCatalogAgyListingFailureFallsBackToRuntimeCheck(t *testing.T) {
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.AgyModels = stubAgyModels{err: fmt.Errorf("agy: boom")}
	})
	seedListingProvider(t, store, "http://127.0.0.1:1", "fake")
	cat := s.assignmentCatalog(t.Context())
	if ok, reason := cat.runnable("antigravity/z", spec.Reviewer); !ok || reason != assignmentAgyRuntimeReason {
		t.Fatalf("antigravity/z = (%v, %q)", ok, reason)
	}
	if ok, reason := cat.runnable("antigravity/z", spec.Primary); ok || reason != "the agy CLI could not list its models: agy: boom" {
		t.Fatalf("primary antigravity/z = (%v, %q)", ok, reason)
	}
}

func TestAssignmentCatalogIncludesAgyModelsWithoutADriverGate(t *testing.T) {
	var hits atomic.Int64
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.AgyModels = stubAgyModels{models: []spec.Model{{Provider: "antigravity", ID: "x"}}, hits: &hits}
	})
	if err := store.SetModelConfig([]byte(`{"driver":"agy"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	cat := s.assignmentCatalog(t.Context())
	if got := hits.Load(); got == 0 {
		t.Fatal("agy listings = 0, want the antigravity catalog to be probed")
	}
	if ok, reason := cat.runnable("antigravity/x", spec.Primary); !ok {
		t.Fatalf("antigravity/x is not runnable: %s", reason)
	}
	if ok, reason := cat.runnable("antigravity/x", spec.Implementer); !ok {
		t.Fatalf("implementer antigravity/x = (%v, %q)", ok, reason)
	}
}

func assignmentOptionsRequest(t *testing.T, s *Server, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/config/models/assignments/options?"+values.Encode(), nil)
	req.RemoteAddr = loopbackAddr
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func assignmentOptionsServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	var hits atomic.Int64
	fake := listingServer(t, &hits)
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.ProviderModels = llm.NewProviderLister()
		o.AgyModels = stubAgyModels{models: []spec.Model{
			{Provider: "antigravity", ID: "a", Name: "Alpha"},
			{Provider: "antigravity", ID: "b", Name: "Beta"},
		}}
	})
	doc := fmt.Sprintf(`{"providers":{"fake":{"baseURL":%q}}}`, fake.URL)
	if err := store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.SetSecret(settings.ProviderSecretName("fake"), "fake-key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	seedCachedModels(s, core.Model{ID: "antigravity/a", Name: "Alpha"}, core.Model{ID: "antigravity/b", Name: "Beta"})
	return s, fake
}

func TestAssignmentOptionsGroupByProvider(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	values := url.Values{"slot": {"primary"}, "slot.primary": {"antigravity/a"}}
	resp := assignmentOptionsRequest(t, s, values)
	if resp.Code != http.StatusOK {
		t.Fatalf("options status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Antigravity", "Fake", `data-value="antigravity/b"`, `data-value="fake/m1"`, `data-value="fake/m2"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("options are missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, `data-value="antigravity/a"`) {
		t.Fatalf("options list a model already in the slot: %s", body)
	}
	if strings.Index(body, "Antigravity") > strings.Index(body, "Fake") {
		t.Fatalf("Antigravity is not the first group: %s", body)
	}
}

func TestAssignmentOptionsFilterByQuery(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	resp := assignmentOptionsRequest(t, s, url.Values{"slot": {"primary"}, "add.primary": {"m1"}})
	if resp.Code != http.StatusOK {
		t.Fatalf("options status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	if !strings.Contains(body, `data-value="fake/m1"`) {
		t.Fatalf("the filtered options are missing fake/m1: %s", body)
	}
	for _, unwanted := range []string{`data-value="fake/m2"`, `data-value="antigravity/a"`} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("the filtered options still hold %q: %s", unwanted, body)
		}
	}
}

func TestAssignmentOptionsCustomRow(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	custom := assignmentOptionsRequest(t, s, url.Values{"slot": {"primary"}, "add.primary": {"foo/bar"}})
	if custom.Code != http.StatusOK {
		t.Fatalf("options status = %d: %s", custom.Code, custom.Body.String())
	}
	body := custom.Body.String()
	if !strings.Contains(body, assignmentCustomGroup) || !strings.Contains(body, `data-value="foo/bar"`) {
		t.Fatalf("the custom row is missing: %s", body)
	}
	plain := assignmentOptionsRequest(t, s, url.Values{"slot": {"primary"}, "add.primary": {"foo"}})
	if strings.Contains(plain.Body.String(), assignmentCustomGroup) {
		t.Fatalf("a bare id produced a custom row: %s", plain.Body.String())
	}
}

func TestAssignmentOptionsEmptyState(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	resp := assignmentOptionsRequest(t, s, url.Values{"slot": {"primary"}, "add.primary": {"nothing-matches"}})
	if resp.Code != http.StatusOK {
		t.Fatalf("options status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	if !strings.Contains(body, "No runnable models match") {
		t.Fatalf("the empty state is missing: %s", body)
	}
	if strings.Contains(body, "data-ui-combo-option") {
		t.Fatalf("the empty state offers a selectable row: %s", body)
	}
}

func TestAssignmentOptionsRejectsUnknownSlot(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	resp := assignmentOptionsRequest(t, s, url.Values{"slot": {"mystery"}})
	if resp.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", resp.Code, resp.Body.String())
	}
}

func TestConfigPageAssignmentsRenderPicker(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	body := getConfig(t, s).Body.String()
	for _, want := range []string{`data-ui-combo-submit="assignment-add-primary"`, `id="assignment-add-primary"`, `name="add.primary"`, `hx-get="/config/models/assignments/options?slot=primary"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("the assignment card is missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "assignment-"+"model-options") {
		t.Fatalf("the assignment card still renders the shared datalist: %s", body)
	}
}
