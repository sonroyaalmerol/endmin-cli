package webui

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/netguard"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func newTenantServer(t *testing.T, mutate func(*Options)) (*Server, *settings.Store, string) {
	t.Helper()
	agentDir := t.TempDir()
	root := t.TempDir()
	store, err := settings.Open(agentDir)
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	c, err := core.New(
		core.WithAgentDir(agentDir),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithDriver(core.APIDriver(core.APIOptions{Models: []string{"zai/glm-5"}})),
	)
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	opts := Options{
		Logger:     slog.New(slog.DiscardHandler),
		AgentDir:   agentDir,
		DefaultCwd: root,
		Settings:   store,
		Tenant:     &Tenant{Root: root, Username: "alice", Admin: true, AntigravityHome: t.TempDir()},
	}
	if mutate != nil {
		mutate(&opts)
	}
	s := New(c, opts)
	t.Cleanup(s.Close)
	return s, store, root
}

func TestTenantDirBrowserConfinesToRoot(t *testing.T) {
	s, _, root := newTenantServer(t, nil)
	inside := filepath.Join(root, "inside")
	mustMkdir(t, inside)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	escape := filepath.Join(root, "escape")
	if err := os.Symlink(outside, escape); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	sibling := root + "2"
	mustMkdir(t, sibling)
	if err := os.WriteFile(filepath.Join(sibling, "sibling-marker.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write sibling marker: %v", err)
	}
	cases := []struct {
		name string
		path string
	}{
		{"outside", outside},
		{"parent", filepath.Join(root, "..")},
		{"sibling prefix", sibling},
		{"symlink escape", escape},
		{"tilde escape", "~/../" + filepath.Base(outside)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := get(t, s, "/fs/dirs?path="+url.QueryEscape(tc.path), nil)
			if page.Code != http.StatusOK {
				t.Fatalf("status = %d", page.Code)
			}
			body := page.Body.String()
			if !strings.Contains(body, `data-dir-path="~"`) {
				t.Fatalf("browser did not clamp %q to the root: %s", tc.path, body)
			}
			if strings.Contains(body, "secret.txt") || strings.Contains(body, "sibling-marker.txt") {
				t.Fatalf("browser leaked entries outside the root: %s", body)
			}
			if !strings.Contains(body, ">~<") {
				t.Fatalf("breadcrumbs do not start with ~: %s", body)
			}
		})
	}
	page := get(t, s, "/fs/dirs?path="+url.QueryEscape(inside), nil)
	if page.Code != http.StatusOK {
		t.Fatalf("inside status = %d", page.Code)
	}
	if !strings.Contains(page.Body.String(), "~/inside") {
		t.Fatal("browser did not keep an inside path")
	}
}

func TestTenantMkdirStaysInsideRoot(t *testing.T) {
	s, _, root := newTenantServer(t, nil)
	outside := t.TempDir()
	created := postForm(t, s, "/fs/mkdir", url.Values{"path": {outside}, "name": {"clamped"}, "target": {"cwd"}})
	if created.Code != http.StatusOK {
		t.Fatalf("mkdir status = %d", created.Code)
	}
	inside := filepath.Join(root, "clamped")
	info, err := os.Stat(inside)
	if err != nil {
		t.Fatalf("stat clamped dir: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mkdir mode = %04o, want 0700", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(outside, "clamped")); !os.IsNotExist(err) {
		t.Fatalf("mkdir escaped the root: %v", err)
	}
}

func TestTenantStartRunRejectsOutsideRoot(t *testing.T) {
	s, _, root := newTenantServer(t, nil)
	outside := t.TempDir()
	escape := filepath.Join(root, "escape")
	if err := os.Symlink(outside, escape); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	cases := []struct {
		name string
		form url.Values
	}{
		{"outside cwd", url.Values{"text": {"do work"}, "cwd": {outside}}},
		{"parent cwd", url.Values{"text": {"do work"}, "cwd": {root + "/.."}}},
		{"symlink cwd", url.Values{"text": {"do work"}, "cwd": {escape}}},
		{"outside add dir", url.Values{"text": {"do work"}, "cwd": {root}, "add_dirs": {outside}}},
		{"sibling add dir", url.Values{"text": {"do work"}, "cwd": {root}, "add_dirs": {root + "2"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := postForm(t, s, "/runs", tc.form)
			if resp.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403: %s", resp.Code, resp.Body.String())
			}
			if !strings.Contains(resp.Body.String(), "home directory") {
				t.Fatalf("message = %q", resp.Body.String())
			}
		})
	}
	if dir, err := s.tenantDir(""); err != nil || dir != s.tenantRoot {
		t.Fatalf("empty cwd = (%q, %v), want the root", dir, err)
	}
}

func TestTenantConfigAllowlist(t *testing.T) {
	s, store, _ := newTenantServer(t, nil)
	for _, key := range []string{"web.addr", "log.level", "driver", "agy.path", "add_dirs", "web.remote_config_writes", "fs.advertise"} {
		resp := configForm(t, s, "/config/settings/"+key, url.Values{"value": {"x"}}, loopbackAddr)
		if resp.Code != http.StatusForbidden {
			t.Fatalf("POST %s status = %d, want 403", key, resp.Code)
		}
	}
	writable := map[string]string{
		"default.model":      "live-model",
		"default.effort":     "high",
		"permission.timeout": "30s",
		"cancel.grace":       "5s",
	}
	for key, value := range writable {
		resp := configForm(t, s, "/config/settings/"+key, url.Values{"value": {value}}, loopbackAddr)
		if resp.Code != http.StatusSeeOther {
			t.Fatalf("POST %s status = %d, want 303: %s", key, resp.Code, resp.Body.String())
		}
	}
	list := configForm(t, s, "/config/settings/skills.enabled", url.Values{"list": {"1"}, "item": {"skill-one", "skill-two"}}, loopbackAddr)
	if list.Code != http.StatusSeeOther {
		t.Fatalf("POST skills.enabled status = %d, want 303: %s", list.Code, list.Body.String())
	}
	if value, err := store.String("default.model"); err != nil || value != "live-model" {
		t.Fatalf("default.model = (%q, %v)", value, err)
	}
	reset := configForm(t, s, "/config/settings/web.addr/reset", url.Values{}, loopbackAddr)
	if reset.Code != http.StatusForbidden {
		t.Fatalf("reset hidden key status = %d, want 403", reset.Code)
	}
	restart := configForm(t, s, "/config/restart", url.Values{}, loopbackAddr)
	if restart.Code != http.StatusNotImplemented {
		t.Fatalf("restart status = %d, want 501", restart.Code)
	}
	page := get(t, s, "/config", nil)
	body := page.Body.String()
	for _, hidden := range []string{"web.addr", "log.level", "Restart required", "Restart now"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("config page exposes %q", hidden)
		}
	}
	for _, shown := range []string{"default.model", "default.effort", "permission.timeout", "cancel.grace", "skills.enabled"} {
		if !strings.Contains(body, shown) {
			t.Fatalf("config page missing allowlisted %q", shown)
		}
	}
}

func TestTenantModelConfigRestrictions(t *testing.T) {
	s, store, _ := newTenantServer(t, nil)
	base := []byte(`{"driver":"api","preferences":["zai/glm-5"],"roles":{"reviewer":["zai/glm-5"]},"providers":{"proxy":{"baseURL":"https://proxy.example/v1","apiKeyEnv":"PROXY_KEY"}}}`)
	if err := store.SetModelConfig(base); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	driver := configForm(t, s, "/config/models", url.Values{
		"driver":                    {"agy"},
		"pref":                      {"zai/glm-5", "antigravity/gemini-x"},
		"role.reviewer":             {"antigravity/gemini-x"},
		"provider.row":              {"p0"},
		"provider.p0.name":          {"proxy"},
		"provider.p0.baseURL":       {"https://proxy.example/v1"},
		"provider.p0.apiKeyEnv":     {"PROXY_KEY"},
		"provider.p0.jsonSchema":    {"true"},
		"provider.p0.tools":         {"true"},
		"skills.mode":               {""},
		"evidence.enabled":          {""},
		"evidence.preExecuteChecks": {""},
	}, loopbackAddr)
	if driver.Code != http.StatusSeeOther {
		t.Fatalf("model save status = %d: %s", driver.Code, driver.Body.String())
	}
	stored, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if stored.Driver != "agy" {
		t.Fatalf("driver = %q, want agy", stored.Driver)
	}
	if !slices.Contains(stored.Chain(role.Primary), "antigravity/gemini-x") {
		t.Fatalf("primary = %v, want the antigravity entry", stored.Chain(role.Primary))
	}
	if !slices.Contains(stored.Chain(role.Reviewer), "antigravity/gemini-x") {
		t.Fatalf("reviewer chain = %v, want the antigravity entry", stored.Chain(role.Reviewer))
	}
	acp := configForm(t, s, "/config/models", url.Values{"doc": {`{"driver":"acp"}`}}, loopbackAddr)
	if acp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("acp raw status = %d, want 422: %s", acp.Code, acp.Body.String())
	}
	if !strings.Contains(acp.Body.String(), "driver") || !strings.Contains(acp.Body.String(), "acp") {
		t.Fatalf("acp rejection missing the field: %s", acp.Body.String())
	}
	acpForm := configForm(t, s, "/config/models", url.Values{"driver": {"acp"}}, loopbackAddr)
	if acpForm.Code != http.StatusUnprocessableEntity {
		t.Fatalf("acp form status = %d, want 422: %s", acpForm.Code, acpForm.Body.String())
	}
	page := get(t, s, "/config", nil)
	body := page.Body.String()
	if strings.Contains(body, "API key env") {
		t.Fatal("tenant config page exposes the API key env input")
	}
	if !strings.Contains(body, `name="driver"`) {
		t.Fatal("tenant config page hides the driver control")
	}
	if !strings.Contains(body, `value="agy"`) {
		t.Fatal("tenant config page hides the agy driver option")
	}
	if strings.Contains(body, `value="acp"`) {
		t.Fatal("tenant config page exposes the acp driver option")
	}
}

func TestTenantProviderEgressGuard(t *testing.T) {
	s, store, _ := newTenantServer(t, func(o *Options) {
		o.Tenant.Egress = &netguard.Policy{}
	})
	for _, tc := range []struct {
		name    string
		baseURL string
	}{
		{name: "loopback", baseURL: "http://127.0.0.1:11434/v1"},
		{name: "localhost", baseURL: "http://localhost:8080/v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := configForm(t, s, "/config/models", url.Values{
				"driver":              {"api"},
				"provider.row":        {"p0"},
				"provider.p0.name":    {"local"},
				"provider.p0.baseURL": {tc.baseURL},
			}, loopbackAddr)
			if resp.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
			}
			body := resp.Body.String()
			if !strings.Contains(body, "providers.local") || !strings.Contains(body, "private or internal") {
				t.Fatalf("rejection missing the field and reason: %s", body)
			}
		})
	}
	raw := configForm(t, s, "/config/models", url.Values{
		"doc": {`{"driver":"api","providers":{"local":{"baseURL":"http://127.0.0.1:11434/v1"}}}`},
	}, loopbackAddr)
	if raw.Code != http.StatusUnprocessableEntity {
		t.Fatalf("raw doc status = %d, want 422: %s", raw.Code, raw.Body.String())
	}
	if !strings.Contains(raw.Body.String(), "providers.local") {
		t.Fatalf("raw doc rejection missing the field: %s", raw.Body.String())
	}
	saved := configForm(t, s, "/config/models", url.Values{
		"driver":              {"api"},
		"provider.row":        {"p0"},
		"provider.p0.name":    {"remote"},
		"provider.p0.baseURL": {"https://api.example.com/v1"},
	}, loopbackAddr)
	if saved.Code != http.StatusSeeOther {
		t.Fatalf("public base URL status = %d, want 303: %s", saved.Code, saved.Body.String())
	}
	stored, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := stored.Providers["remote"].BaseURL; got != "https://api.example.com/v1" {
		t.Fatalf("stored base URL = %q", got)
	}
}

func TestNonTenantProviderBaseURLIsNotGuarded(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configForm(t, s, "/config/models", url.Values{
		"driver":              {"api"},
		"provider.row":        {"p0"},
		"provider.p0.name":    {"local"},
		"provider.p0.baseURL": {"http://127.0.0.1:11434/v1"},
	}, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303: %s", resp.Code, resp.Body.String())
	}
	stored, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := stored.Providers["local"].BaseURL; got != "http://127.0.0.1:11434/v1" {
		t.Fatalf("stored base URL = %q", got)
	}
}

func TestTenantAntigravityOffBlocksAgyModels(t *testing.T) {
	s, _, _ := newTenantServer(t, func(o *Options) {
		o.Tenant.AntigravityOff = true
	})
	roleReject := configForm(t, s, "/config/models", url.Values{"role.reviewer": {"antigravity/gemini-x"}}, loopbackAddr)
	if roleReject.Code != http.StatusUnprocessableEntity {
		t.Fatalf("role reject status = %d, want 422", roleReject.Code)
	}
	if !strings.Contains(roleReject.Body.String(), "roles.reviewer") || !strings.Contains(roleReject.Body.String(), "antigravity") {
		t.Fatalf("role rejection missing the field: %s", roleReject.Body.String())
	}
	prefReject := configForm(t, s, "/config/models", url.Values{"pref": {"antigravity/*"}}, loopbackAddr)
	if prefReject.Code != http.StatusUnprocessableEntity {
		t.Fatalf("pref reject status = %d, want 422", prefReject.Code)
	}
	if !strings.Contains(prefReject.Body.String(), "roles.primary") {
		t.Fatalf("pref rejection missing the field: %s", prefReject.Body.String())
	}
	rawReject := configForm(t, s, "/config/models", url.Values{"doc": {`{"preferences":["antigravity/gemini-x"]}`}}, loopbackAddr)
	if rawReject.Code != http.StatusUnprocessableEntity {
		t.Fatalf("raw reject status = %d, want 422", rawReject.Code)
	}
	if !strings.Contains(rawReject.Body.String(), "roles.primary") {
		t.Fatalf("raw rejection missing the field: %s", rawReject.Body.String())
	}
	driverReject := configForm(t, s, "/config/models", url.Values{"doc": {`{"driver":"agy"}`}}, loopbackAddr)
	if driverReject.Code != http.StatusUnprocessableEntity {
		t.Fatalf("driver reject status = %d, want 422", driverReject.Code)
	}
	if !strings.Contains(driverReject.Body.String(), "driver") {
		t.Fatalf("driver rejection missing the field: %s", driverReject.Body.String())
	}
	body := get(t, s, "/config", nil).Body.String()
	if !strings.Contains(body, `name="driver"`) {
		t.Fatal("tenant config page hides the driver control")
	}
	if strings.Contains(body, `value="agy"`) {
		t.Fatal("tenant config page exposes the agy driver option while antigravity is off")
	}
	if strings.Contains(body, "data-antigravity-card") {
		t.Fatal("tenant config page renders the login card while antigravity is off")
	}
}

func TestTenantConfigRestartUsesTheHook(t *testing.T) {
	restarted := make(chan struct{}, 1)
	s, store, _ := newTenantServer(t, func(o *Options) {
		o.Restart = func() error {
			restarted <- struct{}{}
			return nil
		}
	})
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	page := get(t, s, "/config", nil)
	body := page.Body.String()
	if !strings.Contains(body, "Restart required") || !strings.Contains(body, "models.driver") {
		t.Fatalf("tenant restart banner missing: %s", body)
	}
	if !strings.Contains(body, "Restart workspace") || strings.Contains(body, "Restart endmin-web") {
		t.Fatal("tenant restart banner uses the server-wide copy")
	}
	restart := configForm(t, s, "/config/restart", url.Values{}, loopbackAddr)
	if restart.Code != http.StatusAccepted {
		t.Fatalf("restart status = %d, want 202: %s", restart.Code, restart.Body.String())
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the restart hook was not called")
	}
}

func TestTenantAntigravityTokenSaveAndRemove(t *testing.T) {
	s, _, _ := newTenantServer(t, nil)
	home := s.opts.Tenant.AntigravityHome
	path := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	body := get(t, s, "/config", nil).Body.String()
	if !strings.Contains(body, "data-antigravity-card") || !strings.Contains(body, "not signed in") {
		t.Fatalf("config page missing the antigravity card: %s", body)
	}
	save := configFormHeaders(t, s, "/config/antigravity/token", url.Values{"token": {"  token-value\n  "}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if save.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", save.Code, save.Body.String())
	}
	if strings.Contains(save.Body.String(), "token-value") {
		t.Fatal("the token is echoed back in the response")
	}
	if !strings.Contains(save.Body.String(), "signed in") {
		t.Fatalf("saved card does not report the login: %s", save.Body.String())
	}
	if !strings.Contains(save.Body.String(), "Saved the Antigravity login") {
		t.Fatalf("saved response is missing the toast: %s", save.Body.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if string(data) != "token-value" {
		t.Fatalf("token = %q, want the trimmed value", string(data))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token mode = %04o, want 0600", info.Mode().Perm())
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat token dir: %v", err)
	}
	if dir.Mode().Perm() != 0o700 {
		t.Fatalf("token dir mode = %04o, want 0700", dir.Mode().Perm())
	}
	if strings.Contains(get(t, s, "/config", nil).Body.String(), "token-value") {
		t.Fatal("the token is rendered on the config page")
	}
	del := configFormHeaders(t, s, "/config/antigravity/token/delete", url.Values{}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if del.Code != http.StatusOK {
		t.Fatalf("delete status = %d: %s", del.Code, del.Body.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("token still exists after delete: %v", err)
	}
	if !strings.Contains(del.Body.String(), "not signed in") {
		t.Fatalf("deleted card still reports the login: %s", del.Body.String())
	}
}

func TestTenantAntigravityTokenLimits(t *testing.T) {
	s, _, _ := newTenantServer(t, nil)
	home := s.opts.Tenant.AntigravityHome
	path := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	empty := configForm(t, s, "/config/antigravity/token", url.Values{"token": {"   "}}, loopbackAddr)
	if empty.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty token status = %d, want 422", empty.Code)
	}
	big := configForm(t, s, "/config/antigravity/token", url.Values{"token": {strings.Repeat("a", 64*1024+1)}}, loopbackAddr)
	if big.Code != http.StatusUnprocessableEntity {
		t.Fatalf("oversized token status = %d, want 422", big.Code)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a rejected token was written: %v", err)
	}
}

func TestTenantAntigravityTokenRoutesRequireTheCard(t *testing.T) {
	off, _, _ := newTenantServer(t, func(o *Options) { o.Tenant.AntigravityOff = true })
	for _, target := range []string{"/config/antigravity/token", "/config/antigravity/token/delete"} {
		resp := configForm(t, off, target, url.Values{"token": {"x"}}, loopbackAddr)
		if resp.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404 while antigravity is off", target, resp.Code)
		}
	}
	none, _, _ := newTenantServer(t, func(o *Options) { o.Tenant.AntigravityHome = "" })
	for _, target := range []string{"/config/antigravity/token", "/config/antigravity/token/delete"} {
		resp := configForm(t, none, target, url.Values{"token": {"x"}}, loopbackAddr)
		if resp.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404 without a home", target, resp.Code)
		}
	}
	if body := get(t, none, "/config", nil).Body.String(); strings.Contains(body, "data-antigravity-card") {
		t.Fatal("the login card renders without a home")
	}
}

func TestTenantPagesHideAbsolutePaths(t *testing.T) {
	s, _, root := newTenantServer(t, nil)
	for _, target := range []string{"/workspace", "/config"} {
		body := get(t, s, target, nil).Body.String()
		if strings.Contains(body, root) {
			t.Fatalf("%s leaks the tenant root %q", target, root)
		}
		if strings.Contains(body, s.opts.AgentDir) {
			t.Fatalf("%s leaks the agent dir %q", target, s.opts.AgentDir)
		}
	}
	work := filepath.Join(root, "work")
	mustMkdir(t, work)
	body := get(t, s, "/fs/dirs?path="+url.QueryEscape(work), nil).Body.String()
	if strings.Contains(body, root) {
		t.Fatalf("the dir browser leaks the tenant root: %s", body)
	}
	if !strings.Contains(body, `data-dir-path="~/work"`) {
		t.Fatalf("the dir browser does not use the ~ label: %s", body)
	}
}

func TestTenantSecretsListBuiltinProviders(t *testing.T) {
	s, store, _ := newTenantServer(t, nil)
	page := get(t, s, "/config", nil)
	body := page.Body.String()
	for _, name := range []string{"provider/openai", "provider/deepseek", "provider/openrouter", "provider/zai", "provider/ollama-cloud", "brave"} {
		if !strings.Contains(body, name) {
			t.Fatalf("config page missing secret %q", name)
		}
	}
	resp := configForm(t, s, "/config/secrets/provider/openai", url.Values{"value": {"sk-test-key"}}, remoteAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("tenant secret write status = %d, want 303", resp.Code)
	}
	value, ok, err := store.Secret("provider/openai")
	if err != nil || !ok || value != "sk-test-key" {
		t.Fatalf("secret = (%q, %v, %v)", value, ok, err)
	}
}

func TestTenantLayoutShowsAccount(t *testing.T) {
	s, _, _ := newTenantServer(t, nil)
	page := get(t, s, "/workspace", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("workspace status = %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{"alice", "Sign out", "/admin/users", "/logout", ">Admin<"} {
		if !strings.Contains(body, want) {
			t.Fatalf("tenant layout missing %q", want)
		}
	}
	nonAdmin, _, _ := newTenantServer(t, func(o *Options) {
		o.Tenant = &Tenant{Root: t.TempDir(), Username: "bob", Admin: false}
	})
	plain := get(t, nonAdmin, "/workspace", nil)
	if plain.Code != http.StatusOK {
		t.Fatalf("non-admin workspace status = %d", plain.Code)
	}
	if strings.Contains(plain.Body.String(), "/admin/users") {
		t.Fatal("non-admin tenant sees the admin link")
	}
	if !strings.Contains(plain.Body.String(), "bob") || !strings.Contains(plain.Body.String(), "Sign out") {
		t.Fatal("non-admin tenant layout missing the account controls")
	}
}

func TestNonTenantLayoutHasNoAccountControls(t *testing.T) {
	s, _, _ := newTestServer(t)
	page := get(t, s, "/workspace", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("workspace status = %d", page.Code)
	}
	for _, unwanted := range []string{"Sign out", "/admin/users"} {
		if strings.Contains(page.Body.String(), unwanted) {
			t.Fatalf("single-user layout shows %q", unwanted)
		}
	}
}

func TestTenantContainmentHelper(t *testing.T) {
	root := t.TempDir()
	sibling := root + "2"
	mustMkdir(t, sibling)
	inside := filepath.Join(root, "nested")
	mustMkdir(t, inside)
	cases := []struct {
		name string
		path string
		want bool
	}{
		{"root", root, true},
		{"inside", inside, true},
		{"sibling", sibling, false},
		{"parent", filepath.Dir(root), false},
		{"escape", filepath.Join(root, "..", filepath.Base(filepath.Dir(root))) + "x", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := resolveExistingPath(tc.path)
			if err != nil {
				t.Fatalf("resolveExistingPath: %v", err)
			}
			if got := withinRoot(root, resolved); got != tc.want {
				t.Fatalf("withinRoot(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
	outside := t.TempDir()
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	resolved, err := resolveExistingPath(link)
	if err != nil {
		t.Fatalf("resolveExistingPath link: %v", err)
	}
	if withinRoot(root, resolved) {
		t.Fatalf("symlink escape resolved to %q and is considered inside", resolved)
	}
}

func TestTenantIdentityOverridesTheBakedHeader(t *testing.T) {
	s, _, _ := newTenantServer(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/workspace", nil)
	req = req.WithContext(WithIdentity(req.Context(), "bob", false))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "bob") {
		t.Fatalf("the header does not show the request identity: %s", body)
	}
	if strings.Contains(body, "alice") {
		t.Fatalf("the header still shows the baked identity: %s", body)
	}
	if strings.Contains(body, `href="/admin/users"`) {
		t.Fatalf("the header kept the baked admin link: %s", body)
	}
	req = httptest.NewRequest(http.MethodGet, "/workspace", nil)
	req = req.WithContext(WithIdentity(req.Context(), "root", true))
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	body = rec.Body.String()
	if !strings.Contains(body, `href="/admin/users"`) {
		t.Fatalf("the header hides the admin link for an administrator: %s", body)
	}
}
