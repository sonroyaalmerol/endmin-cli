package webui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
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
	if info.Mode().Perm() != 0o700 && runtime.GOOS != "windows" {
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
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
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
	s, _, _ := newTenantServer(t, nil)
	for _, key := range []string{"web.addr", "log.level", "agy.path", "add_dirs", "web.remote_config_writes", "fs.advertise"} {
		resp := configForm(t, s, "/config/settings/"+key, url.Values{"value": {"x"}}, loopbackAddr)
		if resp.Code != http.StatusForbidden {
			t.Fatalf("POST %s status = %d, want 403", key, resp.Code)
		}
	}
	for _, key := range []string{"default.model", "driver", "driver.command"} {
		resp := configForm(t, s, "/config/settings/"+key, url.Values{"value": {"x"}}, loopbackAddr)
		if resp.Code == http.StatusSeeOther {
			t.Fatalf("POST removed setting %s succeeded instead of failing", key)
		}
	}
	writable := map[string]string{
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
	for _, shown := range []string{"default.effort", "permission.timeout", "cancel.grace", "skills.enabled"} {
		if !strings.Contains(body, shown) {
			t.Fatalf("config page missing allowlisted %q", shown)
		}
	}
}

func TestTenantModelConfigRestrictions(t *testing.T) {
	s, store, _ := newTenantServer(t, nil)
	base := []byte(`{"preferences":["zai/glm-5"],"roles":{"reviewer":["zai/glm-5"]},"providers":{"proxy":{"baseURL":"https://proxy.example/v1","apiKeyEnv":"PROXY_KEY"}}}`)
	if err := store.SetModelConfig(base); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	saved := configForm(t, s, "/config/models", url.Values{
		"role.primary":              {"zai/glm-5", "antigravity/gemini-x"},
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
	if saved.Code != http.StatusSeeOther {
		t.Fatalf("model save status = %d: %s", saved.Code, saved.Body.String())
	}
	stored, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if !slices.Contains(stored.Chain(spec.Primary), "antigravity/gemini-x") {
		t.Fatalf("primary = %v, want the antigravity entry", stored.Chain(spec.Primary))
	}
	if !slices.Contains(stored.Chain(spec.Reviewer), "antigravity/gemini-x") {
		t.Fatalf("reviewer chain = %v, want the antigravity entry", stored.Chain(spec.Reviewer))
	}
	for name, provider := range stored.Providers {
		if provider.Kind != "" && provider.Kind != "api" {
			t.Fatalf("tenant form stored provider %q with kind %q", name, provider.Kind)
		}
	}
	acp := configForm(t, s, "/config/models", url.Values{"doc": {`{"providers":{"tenant-acp":{"kind":"acp","command":"acp"}}}`}}, loopbackAddr)
	if acp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("acp raw status = %d, want 422: %s", acp.Code, acp.Body.String())
	}
	body := acp.Body.String()
	if !strings.Contains(body, "providers.tenant-acp") || !strings.Contains(body, "acp") {
		t.Fatalf("acp rejection missing the provider and kind: %s", body)
	}
	if stored, err := store.ModelConfig(); err != nil {
		t.Fatalf("ModelConfig: %v", err)
	} else if _, ok := stored.Providers["tenant-acp"]; ok {
		t.Fatal("the rejected acp provider was stored")
	}
	page := get(t, s, "/config", nil).Body.String()
	if strings.Contains(page, "API key env") {
		t.Fatal("tenant config page exposes the API key env input")
	}
	if strings.Contains(page, `value="acp"`) {
		t.Fatal("tenant config page exposes the acp provider kind")
	}
}

func TestTenantProviderEgressGuard(t *testing.T) {
	s, store, _ := newTenantServer(t, func(o *Options) {
		o.Tenant.Egress = &basepkg.NetPolicy{}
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
		"doc": {`{"providers":{"local":{"baseURL":"http://127.0.0.1:11434/v1"}}}`},
	}, loopbackAddr)
	if raw.Code != http.StatusUnprocessableEntity {
		t.Fatalf("raw doc status = %d, want 422: %s", raw.Code, raw.Body.String())
	}
	if !strings.Contains(raw.Body.String(), "providers.local") {
		t.Fatalf("raw doc rejection missing the field: %s", raw.Body.String())
	}
	saved := configForm(t, s, "/config/models", url.Values{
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
	rawReject := configForm(t, s, "/config/models", url.Values{"doc": {`{"preferences":["antigravity/gemini-x"]}`}}, loopbackAddr)
	if rawReject.Code != http.StatusUnprocessableEntity {
		t.Fatalf("raw reject status = %d, want 422", rawReject.Code)
	}
	if !strings.Contains(rawReject.Body.String(), "roles.primary") {
		t.Fatalf("raw rejection missing the field: %s", rawReject.Body.String())
	}
	acpReject := configForm(t, s, "/config/models", url.Values{"doc": {`{"providers":{"tenant-acp":{"kind":"acp","command":"acp"}}}`}}, loopbackAddr)
	if acpReject.Code != http.StatusUnprocessableEntity {
		t.Fatalf("acp reject status = %d, want 422", acpReject.Code)
	}
	if !strings.Contains(acpReject.Body.String(), "providers.tenant-acp") {
		t.Fatalf("acp rejection missing the field: %s", acpReject.Body.String())
	}
	body := get(t, s, "/config", nil).Body.String()
	if strings.Contains(body, `value="agy"`) {
		t.Fatal("tenant config page exposes the agy driver option while antigravity is off")
	}
	if strings.Contains(body, `value="acp"`) {
		t.Fatal("tenant config page exposes the acp provider kind while antigravity is off")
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
	if err := store.Set("web.addr", "127.0.0.1:9999"); err != nil {
		t.Fatalf("store.Set: %v", err)
	}
	page := get(t, s, "/config", nil)
	body := page.Body.String()
	if !strings.Contains(body, "Restart required") || !strings.Contains(body, "web.addr") {
		t.Fatalf("tenant restart banner missing: %s", body)
	}
	if !strings.Contains(body, "Restart workspace") || strings.Contains(body, "Restart endmin-web") {
		t.Fatal("tenant restart banner uses the server-wide copy")
	}
	restart := configForm(t, s, "/config/restart", url.Values{}, loopbackAddr)
	if restart.Code != http.StatusAccepted {
		t.Fatalf("restart status = %d, want 202: %s", restart.Code, restart.Body.String())
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-restarted:
	case <-timer.C:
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
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("token mode = %04o, want 0600", info.Mode().Perm())
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat token dir: %v", err)
	}
	if dir.Mode().Perm() != 0o700 && runtime.GOOS != "windows" {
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
			if got := base.Within(root, resolved); got != tc.want {
				t.Fatalf("base.Within(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
	outside := t.TempDir()
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatalf("symlink: %v", err)
	}
	resolved, err := resolveExistingPath(link)
	if err != nil {
		t.Fatalf("resolveExistingPath link: %v", err)
	}
	if base.Within(root, resolved) {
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

const envSentinel = "ENDMIN_SAAS_ENV_SENTINEL"

func testManager(t *testing.T, opts SaaSOptions) *SaaSManager {
	t.Helper()
	if opts.DataDir == "" {
		opts.DataDir = t.TempDir()
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	m, err := OpenSaaS(t.Context(), opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return m
}

func testAccounts(t *testing.T) *AccountStore {
	t.Helper()
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.db"))
	if err != nil {
		t.Fatalf("accounts.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testUser(t *testing.T, store *AccountStore, subject string, admin *bool) User {
	t.Helper()
	user, err := store.UpsertIdentity(Identity{
		Issuer:   "https://id.example.test",
		Subject:  subject,
		Username: subject,
		Email:    subject + "@example.test",
		Admin:    admin,
	})
	if err != nil {
		t.Fatalf("UpsertIdentity: %v", err)
	}
	return user
}

func requireDir(t *testing.T, dir string) {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat %s: %v", dir, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", dir)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o700 {
		t.Fatalf("%s permissions = %o, want 700", dir, perm)
	}
}

func TestTenantsAreIsolated(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOwn})
	first := testUser(t, testAccounts(t), "first", nil)
	second := testUser(t, testAccounts(t), "second", nil)
	entryOne, err := m.acquire(t.Context(), first)
	entryOne.inflight.Add(-1)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entryTwo, err := m.acquire(t.Context(), second)
	entryTwo.inflight.Add(-1)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	t.Cleanup(func() {
		m.Evict(first.ID)
		m.Evict(second.ID)
	})
	one, two := entryOne.tenant, entryTwo.tenant
	if one.Spec.AgentDir == two.Spec.AgentDir || one.Spec.Workspace == two.Spec.Workspace || one.Spec.Home == two.Spec.Home {
		t.Fatalf("tenants share directories: %+v %+v", one.Spec, two.Spec)
	}
	for _, dir := range []string{one.Dir, one.Spec.AgentDir, one.Spec.Workspace, one.Spec.Home} {
		requireDir(t, dir)
	}
	if !strings.Contains(one.Spec.AgentDir, first.ID) || !strings.Contains(two.Spec.AgentDir, second.ID) {
		t.Fatalf("the directories do not derive from the user id: %q %q", one.Spec.AgentDir, two.Spec.AgentDir)
	}
	secretName := settings.ProviderSecretName("openai")
	if err := one.Store.SetSecret(secretName, "first-secret"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	value, ok, err := one.Store.Secret(secretName)
	if err != nil || !ok || value != "first-secret" {
		t.Fatalf("Secret = %q, %v, %v", value, ok, err)
	}
	if _, ok, err := two.Store.Secret(secretName); err != nil || ok {
		t.Fatalf("the second tenant sees the first secret: %v, %v", ok, err)
	}
	if one.Web.Handler() == nil || two.Handler == nil {
		t.Fatal("a tenant has no handler")
	}
}

func TestTenantEnvIsScrubbed(t *testing.T) {
	t.Setenv(envSentinel, "operator-secret")
	var captured SaaSTenantSpec
	m := testManager(t, SaaSOptions{
		AntigravityMode: SaaSAntigravityOwn,
		Build: func(spec SaaSTenantSpec) (*SaaSTenant, error) {
			captured = spec
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "env", nil)
	handler, err := m.Handler(t.Context(), user)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if captured.Env == nil {
		t.Fatal("the tenant spec has no environment")
	}
	for _, entry := range captured.Env {
		if strings.HasPrefix(entry, envSentinel+"=") {
			t.Fatalf("the tenant environment leaked the operator env: %v", captured.Env)
		}
	}
	found := false
	for _, entry := range captured.Env {
		if strings.HasPrefix(entry, "PATH=") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the tenant environment has no PATH: %v", captured.Env)
	}
}

func TestTenantEnvSharedKeepsOperatorHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no user home directory")
	}
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityShared})
	admin := true
	user := testUser(t, testAccounts(t), "shared", &admin)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	found := false
	for _, value := range entry.tenant.Spec.Env {
		if value == "HOME="+home {
			found = true
		}
	}
	if !found {
		t.Fatalf("the shared mode environment has no operator HOME: %v", entry.tenant.Spec.Env)
	}
	if entry.tenant.Spec.Home != filepath.Join(m.opts.DataDir, "users", user.ID, "home") {
		t.Fatalf("shared mode home = %q", entry.tenant.Spec.Home)
	}
	if entry.tenant.Spec.Antigravity != SaaSAntigravityShared {
		t.Fatalf("mode = %q", entry.tenant.Spec.Antigravity)
	}
}

func TestTenantSharedNonAdminUsesOwn(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityShared})
	notAdmin := false
	user := testUser(t, testAccounts(t), "shared-non-admin", &notAdmin)
	if user.Admin {
		t.Fatal("the test user is an administrator")
	}
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	if entry.tenant.Spec.Antigravity != SaaSAntigravityOwn {
		t.Fatalf("mode = %q", entry.tenant.Spec.Antigravity)
	}
	for _, value := range entry.tenant.Spec.Env {
		if strings.HasPrefix(value, "HOME=") {
			t.Fatalf("the non-admin tenant environment has an operator HOME: %v", entry.tenant.Spec.Env)
		}
	}
	want := filepath.Join(m.opts.DataDir, "users", user.ID, "home")
	if entry.tenant.Spec.Home != want {
		t.Fatalf("home = %q, want %q", entry.tenant.Spec.Home, want)
	}
	if entry.tenant.Core.Home() != want {
		t.Fatalf("core home = %q, want %q", entry.tenant.Core.Home(), want)
	}
}

func TestTenantEgressDefaultsGuarded(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOwn})
	user := testUser(t, testAccounts(t), "egress", nil)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	if entry.tenant.Spec.Egress == nil {
		t.Fatal("the tenant has no egress policy")
	}
}

func TestTenantAntigravityOAuthOnlyForOwnMode(t *testing.T) {
	source := settings.NewAgyStaticSource(settings.AgyCredentials{ClientID: "client-id", Secrets: []string{"secret"}})
	own := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOwn, AntigravityOAuth: source})
	ownUser := testUser(t, testAccounts(t), "oauth-own", nil)
	ownEntry, err := own.acquire(t.Context(), ownUser)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	ownEntry.inflight.Add(-1)
	defer own.Evict(ownUser.ID)
	if ownEntry.tenant.Spec.AntigravityOAuth != source {
		t.Fatal("the own-mode tenant has no antigravity oauth source")
	}
	shared := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityShared, AntigravityOAuth: source})
	admin := true
	sharedUser := testUser(t, testAccounts(t), "oauth-shared", &admin)
	sharedEntry, err := shared.acquire(t.Context(), sharedUser)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	sharedEntry.inflight.Add(-1)
	defer shared.Evict(sharedUser.ID)
	if sharedEntry.tenant.Spec.AntigravityOAuth != nil {
		t.Fatal("the shared-mode tenant has an antigravity oauth source")
	}
	notAdmin := false
	downgraded := testUser(t, testAccounts(t), "oauth-downgraded", &notAdmin)
	downgradedEntry, err := shared.acquire(t.Context(), downgraded)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	downgradedEntry.inflight.Add(-1)
	defer shared.Evict(downgraded.ID)
	if downgradedEntry.tenant.Spec.AntigravityOAuth != source {
		t.Fatal("the downgraded tenant has no antigravity oauth source")
	}
}

func TestAntigravityOffDisablesTheBackend(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOff})
	user := testUser(t, testAccounts(t), "off", nil)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	policy := entry.tenant.Core.Registry(specpkg.ModelConfig{}).Policy()
	if !policy.DisableAntigravity {
		t.Fatal("antigravity is not disabled for an off-mode tenant")
	}
	if !policy.DisableACP {
		t.Fatal("acp is not disabled for an off-mode tenant")
	}
	if entry.tenant.Spec.Antigravity != SaaSAntigravityOff {
		t.Fatalf("mode = %q", entry.tenant.Spec.Antigravity)
	}
	if _, _, err := entry.tenant.Core.Registry(specpkg.ModelConfig{}).Resolve("antigravity/some-model"); err == nil {
		t.Fatal("an off-mode tenant still resolves antigravity models")
	}
}

func TestEveryTenantDisablesACP(t *testing.T) {
	for _, mode := range []string{SaaSAntigravityOwn, SaaSAntigravityShared, SaaSAntigravityOff} {
		t.Run(mode, func(t *testing.T) {
			m := testManager(t, SaaSOptions{AntigravityMode: mode})
			admin := true
			user := testUser(t, testAccounts(t), "acp-"+mode, &admin)
			entry, err := m.acquire(t.Context(), user)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			entry.inflight.Add(-1)
			defer m.Evict(user.ID)
			cfg := specpkg.ModelConfig{Providers: map[string]specpkg.Provider{
				"tenant-agent": {Kind: specpkg.ProviderKindACP, Command: "/bin/sh"},
			}}
			registry := entry.tenant.Core.Registry(cfg)
			if !registry.Policy().DisableACP {
				t.Fatal("the tenant does not disable acp")
			}
			if _, _, err := registry.Resolve("tenant-agent/some-model"); err == nil {
				t.Fatal("the tenant resolved an acp model despite the policy")
			}
			if ok, reason := registry.Runnable(t.Context())("tenant-agent/some-model"); ok || !strings.Contains(reason, "acp") {
				t.Fatalf("runnable = %v, %q; want the acp policy to refuse the model", ok, reason)
			}
			if mode != SaaSAntigravityOff && registry.Policy().DisableAntigravity {
				t.Fatal("antigravity is disabled outside off mode")
			}
		})
	}
}

func TestManagerValidation(t *testing.T) {
	if _, err := OpenSaaS(t.Context(), SaaSOptions{}); !errors.Is(err, ErrSaaSInvalidDataDir) {
		t.Fatalf("err = %v, want ErrInvalidDataDir", err)
	}
	dir := t.TempDir()
	if _, err := OpenSaaS(t.Context(), SaaSOptions{DataDir: dir, AntigravityMode: "bogus"}); !errors.Is(err, ErrSaaSInvalidMode) {
		t.Fatalf("err = %v, want ErrInvalidMode", err)
	}
	if _, err := OpenSaaS(t.Context(), SaaSOptions{DataDir: dir, AntigravityMode: SaaSAntigravityOff}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm&0o077 != 0 {
		t.Fatalf("data directory permissions = %o", perm)
	}
}

func TestManagerRejectsInvalidUserID(t *testing.T) {
	m := testManager(t, SaaSOptions{})
	if _, err := m.Handler(t.Context(), User{ID: "../escape"}); !errors.Is(err, ErrSaaSInvalidUserID) {
		t.Fatalf("err = %v, want ErrInvalidUserID", err)
	}
	if _, err := m.Handler(t.Context(), User{}); !errors.Is(err, ErrSaaSInvalidUserID) {
		t.Fatalf("err = %v, want ErrInvalidUserID", err)
	}
}

func TestConcurrentFirstRequestsBuildOneTenant(t *testing.T) {
	var builds atomic.Int32
	release := make(chan struct{})
	m := testManager(t, SaaSOptions{
		Build: func(spec SaaSTenantSpec) (*SaaSTenant, error) {
			builds.Add(1)
			<-release
			return &SaaSTenant{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte(spec.UserID)); err != nil {
					return
				}
			})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "concurrent", nil)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			handler, err := m.Handler(t.Context(), user)
			if err != nil {
				errs <- err
				return
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			if rec.Body.String() != user.ID {
				errs <- errors.New("wrong tenant handler")
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("request: %v", err)
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("builds = %d, want 1", got)
	}
}

func TestRestartEvictsOnlyThatUser(t *testing.T) {
	var mu sync.Mutex
	builds := map[string]int{}
	restarts := map[string]func() error{}
	m := testManager(t, SaaSOptions{
		Build: func(spec SaaSTenantSpec) (*SaaSTenant, error) {
			mu.Lock()
			builds[spec.UserID]++
			restarts[spec.UserID] = spec.Restart
			mu.Unlock()
			return &SaaSTenant{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte(spec.UserID)); err != nil {
					return
				}
			})}, nil
		},
	})
	store := testAccounts(t)
	first := testUser(t, store, "restart-one", nil)
	second := testUser(t, store, "restart-two", nil)
	for _, user := range []User{first, second} {
		handler, err := m.Handler(t.Context(), user)
		if err != nil {
			t.Fatalf("Handler: %v", err)
		}
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	mu.Lock()
	restart := restarts[first.ID]
	mu.Unlock()
	if restart == nil {
		t.Fatal("the tenant spec has no restart hook")
	}
	if err := restart(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		m.mu.Lock()
		_, present := m.tenants[first.ID]
		m.mu.Unlock()
		if !present {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the restart did not evict the tenant")
		}
		time.Sleep(10 * time.Millisecond)
	}
	rebuilt, err := m.Handler(t.Context(), first)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	rebuilt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	mu.Lock()
	firstBuilds, secondBuilds := builds[first.ID], builds[second.ID]
	mu.Unlock()
	if firstBuilds != 2 {
		t.Fatalf("the tenant was not rebuilt: %d", firstBuilds)
	}
	if secondBuilds != 1 {
		t.Fatalf("the restart evicted an unrelated tenant: %d", secondBuilds)
	}
	other, err := m.Handler(t.Context(), second)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	other.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestEvictRemovesTheTenant(t *testing.T) {
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "evict", nil)
	handler, err := m.Handler(t.Context(), user)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	m.Evict(user.ID)
	m.mu.Lock()
	_, present := m.tenants[user.ID]
	m.mu.Unlock()
	if present {
		t.Fatal("the tenant is still registered after eviction")
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

type stubAuth struct {
	store       *AccountStore
	name        string
	callbackErr error
}

func (s *stubAuth) Authenticate(_ http.ResponseWriter, r *http.Request) (User, bool) {
	cookie, err := r.Cookie(OIDCDefaultSessionCookie)
	if err != nil {
		return User{}, false
	}
	user, _, err := s.store.Session(cookie.Value)
	if err != nil {
		return User{}, false
	}
	return user, true
}

func (s *stubAuth) LoginHandler(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/signed-out", http.StatusFound)
}

func (s *stubAuth) CallbackHandler(http.ResponseWriter, *http.Request) error { return s.callbackErr }

func (s *stubAuth) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(OIDCDefaultSessionCookie); err == nil {
		if err := s.store.DeleteSession(cookie.Value); err != nil {
			_ = err
		}
	}
	http.SetCookie(w, &http.Cookie{Name: OIDCDefaultSessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	http.Redirect(w, r, "/signed-out", http.StatusSeeOther)
}

func (s *stubAuth) BackChannelLogout(http.ResponseWriter, *http.Request) {}

func (s *stubAuth) FrontChannelLogout(http.ResponseWriter, *http.Request) {}

func (s *stubAuth) Name() string { return s.name }

func (s *stubAuth) SignedOutPath() string { return OIDCDefaultSignedOutPath }

func newTestFront(t *testing.T, store *AccountStore, m *SaaSManager, claimAdmin bool) (*SaaSFront, *stubAuth) {
	t.Helper()
	auth := &stubAuth{store: store, name: "Test IdP"}
	front := NewSaaSFront(SaaSFrontOptions{
		Accounts:   store,
		Auth:       auth,
		Manager:    m,
		Logger:     slog.New(slog.DiscardHandler),
		ClaimAdmin: claimAdmin,
		Static:     http.NotFoundHandler(),
	})
	return front, auth
}

func sessionFor(t *testing.T, store *AccountStore, user User) *http.Cookie {
	t.Helper()
	token, err := store.CreateSession(AccountSessionData{UserID: user.ID, Expires: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return &http.Cookie{Name: OIDCDefaultSessionCookie, Value: token}
}

func serve(front *SaaSFront, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	front.Handler().ServeHTTP(rec, req)
	return rec
}

func TestFrontRequiresAuthentication(t *testing.T) {
	store := testAccounts(t)
	user := testUser(t, store, "front", nil)
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte("tenant")); err != nil {
					return
				}
			})}, nil
		},
	})
	front, _ := newTestFront(t, store, m, false)
	rec := serve(front, httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if location := rec.Header().Get("Location"); !strings.HasPrefix(location, "/login?next=") {
		t.Fatalf("location = %q", location)
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.Header.Set("HX-Request", "true")
	rec = serve(front, req)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("HX-Redirect") == "" {
		t.Fatalf("htmx status = %d, redirect = %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	req = httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(sessionFor(t, store, user))
	rec = serve(front, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "tenant" {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
}

func TestFrontLoginPage(t *testing.T) {
	store := testAccounts(t)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	rec := serve(front, httptest.NewRequest(http.MethodGet, "http://example.com/login?next=%2Fhistory", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Sign in with Test IdP") {
		t.Fatalf("body = %s", body)
	}
	if strings.Contains(body, "//evil") {
		t.Fatal("the login page rendered an unsafe next target")
	}
	rec = serve(front, httptest.NewRequest(http.MethodGet, "http://example.com/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
}

func TestAdminDisablesUserAndEvicts(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "admin-user", nil)
	target := testUser(t, store, "target-user", nil)
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil
		},
	})
	front, _ := newTestFront(t, store, m, false)
	adminCookie := sessionFor(t, store, admin)
	targetCookie := sessionFor(t, store, target)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(targetCookie)
	serve(front, req)
	req = httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+target.ID+"/disable", nil)
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(adminCookie)
	rec := serve(front, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	stored, err := store.User(target.ID)
	if err != nil {
		t.Fatalf("User: %v", err)
	}
	if !stored.Disabled {
		t.Fatal("the user was not disabled")
	}
	req = httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(targetCookie)
	rec = serve(front, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("disabled user status = %d, want a login redirect", rec.Code)
	}
	m.mu.Lock()
	_, present := m.tenants[target.ID]
	m.mu.Unlock()
	if present {
		t.Fatal("the disabled tenant was not evicted")
	}
}

func TestAdminRequiresAdmin(t *testing.T) {
	store := testAccounts(t)
	testUser(t, store, "real-admin", nil)
	user := testUser(t, store, "plain-user", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/admin/users", nil)
	req.AddCookie(sessionFor(t, store, user))
	rec := serve(front, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestAdminLastAdminIsReported(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "solo-admin", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+admin.ID+"/admin", strings.NewReader("admin=false"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(sessionFor(t, store, admin))
	rec := serve(front, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), ErrLastAdmin.Error()) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestAdminToggleIsDisabledWithClaimAdmin(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "claim-admin", nil)
	target := testUser(t, store, "claim-target", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, true)
	req := httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+target.ID+"/admin", strings.NewReader("admin=true"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(sessionFor(t, store, admin))
	rec := serve(front, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "managed by the identity provider claim") {
		t.Fatalf("body lacks the explanation: %s", rec.Body.String())
	}
	stored, err := store.User(target.ID)
	if err != nil {
		t.Fatalf("User: %v", err)
	}
	if stored.Admin {
		t.Fatal("the admin flag changed despite the claim-driven mode")
	}
}

func TestAdminUsersPage(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "listing-admin", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/admin/users", nil)
	req.AddCookie(sessionFor(t, store, admin))
	rec := serve(front, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"listing-admin", "https://id.example.test", "ACTIVE"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body lacks %q", want)
		}
	}
}

func TestCrossOriginProtectionBlocksAdminPosts(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "csrf-admin", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+admin.ID+"/disable", nil)
	req.Header.Set("Origin", "http://evil.example")
	req.AddCookie(sessionFor(t, store, admin))
	rec := serve(front, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestCloseShutsDownTenants(t *testing.T) {
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "close", nil)
	handler, err := m.Handler(t.Context(), user)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	m.Shutdown()
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := m.Handler(t.Context(), user); !errors.Is(err, ErrSaaSManagerClosed) {
		t.Fatalf("err = %v, want ErrManagerClosed", err)
	}
}

func TestSettingsStoreIsPerTenant(t *testing.T) {
	dir := t.TempDir()
	first, err := settings.Open(filepath.Join(dir, "one"))
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	defer func() { _ = first.Close() }()
	second, err := settings.Open(filepath.Join(dir, "two"))
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	defer func() { _ = second.Close() }()
	if err := first.Set("default.model", "one/model"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	value, err := second.String("default.model")
	if err != nil {
		t.Fatalf("String: %v", err)
	}
	if value == "one/model" {
		t.Fatal("settings stores are not isolated")
	}
}

func TestRestartHookDoesNotDeadlock(t *testing.T) {
	m := testManager(t, SaaSOptions{})
	store := testAccounts(t)
	user := testUser(t, store, "restart-deadlock", nil)
	front, _ := newTestFront(t, store, m, false)
	cookie := sessionFor(t, store, user)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(cookie)
	if rec := serve(front, req); rec.Code != http.StatusOK {
		t.Fatalf("workspace status = %d: %s", rec.Code, rec.Body.String())
	}
	m.mu.Lock()
	entry := m.tenants[user.ID]
	m.mu.Unlock()
	if entry == nil {
		t.Fatal("the tenant was not registered")
	}
	req = httptest.NewRequest(http.MethodPost, "http://example.com/config/restart", nil)
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(cookie)
	if rec := serve(front, req); rec.Code != http.StatusAccepted {
		t.Fatalf("restart status = %d: %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		m.mu.Lock()
		done := entry.done
		m.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the restarted tenant was never closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	req = httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(cookie)
	if rec := serve(front, req); rec.Code != http.StatusOK {
		t.Fatalf("rebuilt status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEvictedTenantClosesAfterInflightRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				close(started)
				<-release
			})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "inflight", nil)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	go func() {
		entry.tenant.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		m.release(entry)
	}()
	<-started
	m.Evict(user.ID)
	m.mu.Lock()
	done := entry.done
	m.mu.Unlock()
	if done {
		t.Fatal("the tenant closed while a request was in flight")
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		done = entry.done
		m.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the evicted tenant was never closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAdminToggleUpdatesHeaderWithoutRebuild(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "toggle-admin", nil)
	target := testUser(t, store, "toggle-target", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	targetCookie := sessionFor(t, store, target)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(targetCookie)
	if rec := serve(front, req); rec.Code != http.StatusOK {
		t.Fatalf("workspace status = %d: %s", rec.Code, rec.Body.String())
	}
	m.mu.Lock()
	before := m.tenants[target.ID]
	m.mu.Unlock()
	if before == nil {
		t.Fatal("the tenant was not registered")
	}
	req = httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+target.ID+"/admin", strings.NewReader("admin=true"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(sessionFor(t, store, admin))
	if rec := serve(front, req); rec.Code != http.StatusSeeOther {
		t.Fatalf("toggle status = %d: %s", rec.Code, rec.Body.String())
	}
	stored, err := store.User(target.ID)
	if err != nil {
		t.Fatalf("User: %v", err)
	}
	if !stored.Admin {
		t.Fatal("the admin flag did not change")
	}
	req = httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(targetCookie)
	rec := serve(front, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("workspace status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "toggle-target") {
		t.Fatalf("the header does not show the username: %s", body)
	}
	if !strings.Contains(body, `href="/admin/users"`) {
		t.Fatalf("the header hides the admin link from a new administrator: %s", body)
	}
	m.mu.Lock()
	after := m.tenants[target.ID]
	m.mu.Unlock()
	if after != before {
		t.Fatal("the admin toggle rebuilt the tenant")
	}
}

func TestTenantBuildErrorIsNotDisclosed(t *testing.T) {
	store := testAccounts(t)
	user := testUser(t, store, "build-failure", nil)
	dir := t.TempDir()
	m := testManager(t, SaaSOptions{
		DataDir: dir,
		Build: func(spec SaaSTenantSpec) (*SaaSTenant, error) {
			return nil, fmt.Errorf("cannot prepare %s", spec.Dir)
		},
	})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(sessionFor(t, store, user))
	rec := serve(front, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, m.opts.DataDir) || strings.Contains(body, "cannot prepare") {
		t.Fatalf("the response disclosed the build failure: %s", body)
	}
	if !strings.Contains(body, "Internal Server Error") {
		t.Fatalf("the response lacks the generic message: %s", body)
	}
}

func TestCallbackErrorsAreCategorized(t *testing.T) {
	store := testAccounts(t)
	m := testManager(t, SaaSOptions{})
	front, auth := newTestFront(t, store, m, false)
	cases := []struct {
		err     error
		status  int
		message string
	}{
		{fmt.Errorf("%w: detail", ErrOIDCDenied), http.StatusBadRequest, "denied by the identity provider"},
		{fmt.Errorf("%w: detail", ErrOIDCInvalidState), http.StatusBadRequest, "sign-in expired"},
		{fmt.Errorf("%w: detail", ErrOIDCDisallowed), http.StatusForbidden, "not allowed"},
		{fmt.Errorf("%w: detail", ErrOIDCDisabled), http.StatusForbidden, "disabled"},
	}
	for _, tc := range cases {
		auth.callbackErr = tc.err
		rec := serve(front, httptest.NewRequest(http.MethodGet, "http://example.com/auth/callback", nil))
		if rec.Code != tc.status {
			t.Fatalf("%v status = %d, want %d", tc.err, rec.Code, tc.status)
		}
		body := rec.Body.String()
		if !strings.Contains(body, tc.message) {
			t.Fatalf("%v body lacks %q: %s", tc.err, tc.message, body)
		}
		if strings.Contains(body, "detail") {
			t.Fatalf("%v body leaked the error detail: %s", tc.err, body)
		}
	}
}

func TestAntigravityHomeModes(t *testing.T) {
	for _, mode := range []string{SaaSAntigravityOwn, SaaSAntigravityOff} {
		t.Run(mode, func(t *testing.T) {
			m := testManager(t, SaaSOptions{AntigravityMode: mode})
			user := testUser(t, testAccounts(t), "home-"+mode, nil)
			entry, err := m.acquire(t.Context(), user)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			entry.inflight.Add(-1)
			defer m.Evict(user.ID)
			if entry.tenant.Spec.Home == "" {
				t.Fatal("the tenant spec has no home")
			}
			if got := entry.tenant.Core.Home(); got != entry.tenant.Spec.Home {
				t.Fatalf("core home = %q, want %q", got, entry.tenant.Spec.Home)
			}
		})
	}
}

func TestTenantRegistryTreatsEveryKindAsAModel(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOwn})
	user := testUser(t, testAccounts(t), "registry-kinds", nil)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	cfg := specpkg.ModelConfig{Providers: map[string]specpkg.Provider{
		"local-api": {BaseURL: "https://api.example.test/v1", APIKeyEnv: "LOCAL_API_KEY"},
	}}
	registry := entry.tenant.Core.Registry(cfg)
	apiBackend, ref, err := registry.Resolve("local-api/some-model")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if apiBackend.Kind() != specpkg.ProviderKindAPI {
		t.Fatalf("kind = %q, want api", apiBackend.Kind())
	}
	if ref.Provider != "local-api" || ref.ID != "some-model" {
		t.Fatalf("ref = %+v", ref)
	}
	antigravityBackend, ref, err := registry.Resolve("antigravity/some-model")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if antigravityBackend.Kind() != specpkg.ProviderKindAntigravity {
		t.Fatalf("kind = %q, want antigravity", antigravityBackend.Kind())
	}
	if ref.Provider != specpkg.ProviderAntigravity || ref.ID != "some-model" {
		t.Fatalf("ref = %+v", ref)
	}
	if _, ref, err := registry.Resolve("some-model"); err != nil {
		t.Fatalf("Resolve bare id: %v", err)
	} else if ref.Provider != specpkg.ProviderAntigravity {
		t.Fatalf("bare id provider = %q, want antigravity", ref.Provider)
	}
}

func newAntigravityLoginServer(t *testing.T, source *settings.AgySource) *Server {
	t.Helper()
	s, _, _ := newTenantServer(t, func(o *Options) {
		o.AntigravityOAuth = source
	})
	return s
}

func staticAntigravitySource(t *testing.T) *settings.AgySource {
	t.Helper()
	return settings.NewAgyStaticSource(settings.AgyCredentials{ClientID: "test-client", Secrets: []string{"test-secret"}})
}

func TestAntigravityLoginRedirectsWithState(t *testing.T) {
	s := newAntigravityLoginServer(t, staticAntigravitySource(t))
	rec := get(t, s, "/config/antigravity/login", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302: %s", rec.Code, rec.Body.String())
	}
	location := rec.Header().Get("Location")
	if !strings.HasPrefix(location, "https://accounts.google.com/o/oauth2/auth?") {
		t.Fatalf("location = %q", location)
	}
	if !strings.Contains(location, "state=") || !strings.Contains(location, "code_challenge_method=S256") {
		t.Fatalf("location is missing the state or pkce challenge: %q", location)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control = %q", rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("referrer-policy = %q", rec.Header().Get("Referrer-Policy"))
	}
	if s.agyPending == nil {
		t.Fatal("the pending login was not stored")
	}
	if len(s.agyPending.State) < 32 {
		t.Fatalf("state is too short: %q", s.agyPending.State)
	}
}

func TestAntigravityCardSignedInOffersReSignInForm(t *testing.T) {
	s := newAntigravityLoginServer(t, staticAntigravitySource(t))
	path := settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"token":{"access_token":"stored"}}`), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	body := get(t, s, "/config", nil).Body.String()
	if !strings.Contains(body, "Sign in again") {
		t.Fatalf("signed-in card is missing the sign in again link: %s", body)
	}
	if !strings.Contains(body, `hx-post="/config/antigravity/login/complete"`) {
		t.Fatalf("signed-in card is missing the re-sign-in code form: %s", body)
	}
	if !strings.Contains(body, "Paste the new code") {
		t.Fatalf("signed-in card is missing the code input label: %s", body)
	}
}

func TestAntigravityCardHidesSignInAgainWhenUnavailable(t *testing.T) {
	s := newAntigravityLoginServer(t, nil)
	path := settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"token":{"access_token":"stored"}}`), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	body := get(t, s, "/config", nil).Body.String()
	if strings.Contains(body, "Sign in again") {
		t.Fatal("the sign in again link renders while sign-in is unavailable")
	}
	if strings.Contains(body, `hx-post="/config/antigravity/login/complete"`) {
		t.Fatal("the re-sign-in code form renders while sign-in is unavailable")
	}
}

func TestAntigravityLoginUnavailable(t *testing.T) {
	s := newAntigravityLoginServer(t, nil)
	rec := get(t, s, "/config/antigravity/login", nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303: %s", rec.Code, rec.Body.String())
	}
	if location := rec.Header().Get("Location"); location != "/config?agy=unavailable" {
		t.Fatalf("location = %q", location)
	}
	page := get(t, s, "/config?agy=unavailable", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK {
		t.Fatalf("config status = %d", page.Code)
	}
	if !strings.Contains(body, "Google sign-in is not configured on this server; ask the operator.") {
		t.Fatalf("config page is missing the unavailable notice: %s", body)
	}
	if strings.Contains(body, "Sign in with Google") {
		t.Fatal("the sign-in button renders while sign-in is unavailable")
	}
	plain := get(t, s, "/config", nil).Body.String()
	if !strings.Contains(plain, "Google sign-in is not configured on this server; ask the operator.") {
		t.Fatalf("config page only shows the unavailable notice with the query flag: %s", plain)
	}
}

func TestAntigravityLoginCompleteRejectsWrongState(t *testing.T) {
	s := newAntigravityLoginServer(t, staticAntigravitySource(t))
	s.agyPending = &settings.AgyPending{State: "expected-state", Verifier: "verifier", Expires: time.Now().Add(time.Minute)}
	rec := configFormHeaders(t, s, "/config/antigravity/login/complete", url.Values{"code": {"code=abc&state=other-state"}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "different sign-in attempt") {
		t.Fatalf("response is missing the state mismatch message: %s", rec.Body.String())
	}
	if s.agyPending == nil {
		t.Fatal("the pending login was cleared on a state mismatch")
	}
	if _, err := os.Stat(settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)); !os.IsNotExist(err) {
		t.Fatalf("a rejected code wrote a token file: %v", err)
	}
}

func TestAntigravityLoginCompleteRejectsExpiredPending(t *testing.T) {
	s := newAntigravityLoginServer(t, staticAntigravitySource(t))
	s.agyPending = &settings.AgyPending{State: "state", Verifier: "verifier", Expires: time.Now().Add(-time.Second)}
	rec := configFormHeaders(t, s, "/config/antigravity/login/complete", url.Values{"code": {"abc"}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Sign-in expired") {
		t.Fatalf("response is missing the expiry message: %s", rec.Body.String())
	}
	if s.agyPending != nil {
		t.Fatal("the expired pending login was kept")
	}
	if _, err := os.Stat(settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)); !os.IsNotExist(err) {
		t.Fatalf("an expired login wrote a token file: %v", err)
	}
}

func TestAntigravityLoginCompleteSuccess(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"alice@example.com"}`))
	idToken := "header." + payload + ".signature"
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "ACCESS-TOKEN-VALUE",
			"refresh_token": "REFRESH-TOKEN-VALUE",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"id_token":      idToken,
		})
	}))
	t.Cleanup(tokenServer.Close)
	creds := settings.AgyCredentials{ClientID: "test-client", Secrets: []string{"test-secret"}}.WithTokenURL(tokenServer.URL)
	s, _, _ := newTenantServer(t, func(o *Options) {
		o.AntigravityOAuth = settings.NewAgyStaticSource(creds)
		o.Tenant.Egress = &base.NetPolicy{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}
	})
	s.agyPending = &settings.AgyPending{State: "state-value", Verifier: "verifier-value", Expires: time.Now().Add(time.Minute)}
	rec := configFormHeaders(t, s, "/config/antigravity/login/complete", url.Values{"code": {"code-value"}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Connected as alice@example.com.") {
		t.Fatalf("response is missing the connected identity: %s", body)
	}
	for _, secret := range []string{"ACCESS-TOKEN-VALUE", "REFRESH-TOKEN-VALUE", "code-value", "verifier-value", tokenServer.URL} {
		if strings.Contains(body, secret) {
			t.Fatalf("response leaks %q: %s", secret, body)
		}
	}
	if s.agyPending != nil {
		t.Fatal("the pending login was not cleared after success")
	}
	path := settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("token mode = %04o, want 0600", info.Mode().Perm())
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	var parsed settings.AgyTokenFile
	if err := json.Unmarshal(stored, &parsed); err != nil {
		t.Fatalf("unmarshal token: %v", err)
	}
	if parsed.Token.AccessToken != "ACCESS-TOKEN-VALUE" || parsed.Token.RefreshToken != "REFRESH-TOKEN-VALUE" {
		t.Fatalf("stored token does not match: %+v", parsed)
	}
	if parsed.AuthMethod != "consumer" || parsed.IDToken != idToken {
		t.Fatalf("stored token metadata does not match: %+v", parsed)
	}
	page := get(t, s, "/config", nil).Body.String()
	if !strings.Contains(page, "Connected as alice@example.com") {
		t.Fatalf("config page is missing the connected identity: %s", page)
	}
	if strings.Contains(page, "ACCESS-TOKEN-VALUE") || strings.Contains(page, "REFRESH-TOKEN-VALUE") {
		t.Fatal("the config page renders a token value")
	}
}

func TestAntigravityLoginRoutesRequireTheCard(t *testing.T) {
	off := newAntigravityLoginServer(t, staticAntigravitySource(t))
	off.opts.Tenant.AntigravityOff = true
	if rec := get(t, off, "/config/antigravity/login", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("login status = %d, want 404", rec.Code)
	}
	if rec := configForm(t, off, "/config/antigravity/login/complete", url.Values{}, loopbackAddr); rec.Code != http.StatusNotFound {
		t.Fatalf("complete status = %d, want 404", rec.Code)
	}
	locked := newAntigravityLoginServer(t, staticAntigravitySource(t))
	locked.opts.Settings = nil
	if rec := get(t, locked, "/config/antigravity/login", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("login status = %d, want 403", rec.Code)
	}
	if rec := configForm(t, locked, "/config/antigravity/login/complete", url.Values{}, loopbackAddr); rec.Code != http.StatusForbidden {
		t.Fatalf("complete status = %d, want 403", rec.Code)
	}
}
