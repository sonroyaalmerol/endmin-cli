package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const quickTestKey = "sk-TESTSECRET123"

func quickTestOperatorServer(t *testing.T) *Server {
	t.Helper()
	s, _, _ := newTenantServer(t, func(o *Options) {
		o.Tenant.Egress = &base.NetPolicy{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}
	})
	s.opts.Tenant = nil
	return s
}

func quickTestGet(t *testing.T, s *Server, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = loopbackAddr
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func quickTestForm(t *testing.T, s *Server, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return configFormHeaders(t, s, "/config/providers/test", form, loopbackAddr, map[string]string{"HX-Request": "true"})
}

func TestProviderTestTenantEgressBlocksCustomEndpoint(t *testing.T) {
	var hits int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(fake.Close)
	s, _, _ := newTenantServer(t, func(o *Options) {
		o.Tenant.Egress = &base.NetPolicy{}
	})
	form := url.Values{"preset": {"custom"}, "name": {"private"}, "baseURL": {fake.URL}, "key": {quickTestKey}}
	rec := quickTestForm(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "private or internal address") {
		t.Fatalf("response is missing the egress refusal: %s", body)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("the fake provider received %d requests, want 0", got)
	}
	if strings.Contains(body, quickTestKey) {
		t.Fatalf("the response leaks the key: %s", body)
	}
}

func TestProviderTestListsModels(t *testing.T) {
	var hits int32
	var auth string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/models" {
			t.Errorf("path = %q, want /models", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"id": "zeta"}, {"id": "alpha"}, {"id": "beta"}},
		})
	}))
	t.Cleanup(fake.Close)
	s := quickTestOperatorServer(t)
	form := url.Values{"preset": {"custom"}, "name": {"local"}, "baseURL": {fake.URL + "/"}, "key": {quickTestKey}}
	rec := quickTestForm(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Connected · 3 models") {
		t.Fatalf("response is missing the connected message: %s", body)
	}
	if !strings.Contains(body, `name="model"`) {
		t.Fatalf("response is missing the model select: %s", body)
	}
	if !strings.Contains(body, "Make this my default model") {
		t.Fatalf("response is missing the default checkbox: %s", body)
	}
	if alpha, beta := strings.Index(body, "alpha"), strings.Index(body, "beta"); alpha < 0 || beta < 0 || alpha > beta {
		t.Fatalf("models are not sorted: %s", body)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("the fake provider received %d requests, want 1", got)
	}
	if auth != "Bearer "+quickTestKey {
		t.Fatalf("authorization header = %q", auth)
	}
	if strings.Contains(body, quickTestKey) {
		t.Fatalf("the response leaks the key: %s", body)
	}
}

func TestProviderTestFallsBackToChatCompletions(t *testing.T) {
	var chatHits int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			http.NotFound(w, r)
		case "/chat/completions":
			atomic.AddInt32(&chatHits, 1)
			if r.Header.Get("Authorization") != "Bearer "+quickTestKey {
				t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
			}
			var payload struct {
				Model     string `json:"model"`
				MaxTokens int    `json:"max_tokens"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode body: %v", err)
			}
			if payload.Model != "claude-sonnet-4-5" || payload.MaxTokens != 1 {
				t.Errorf("payload = %+v", payload)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[]}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	t.Cleanup(fake.Close)
	s := quickTestOperatorServer(t)
	preset := providerPreset{ID: "anthropic", Label: "Anthropic", Name: "anthropic", Tools: true, Suggest: []string{"claude-sonnet-4-5"}}
	result := s.providerTest(context.Background(), preset, fake.URL, quickTestKey)
	if !result.OK || result.Message != "Connected · chat check passed" {
		t.Fatalf("fallback result = %+v", result)
	}
	if len(result.Models) != 1 || result.Models[0].Value != "claude-sonnet-4-5" || !result.Models[0].Selected || !result.Default {
		t.Fatalf("fallback models = %+v, want the probed model preselected", result.Models)
	}
	if got := atomic.LoadInt32(&chatHits); got != 1 {
		t.Fatalf("the chat fallback was hit %d times, want 1", got)
	}
	if strings.Contains(result.Message, quickTestKey) {
		t.Fatalf("the result leaks the key: %s", result.Message)
	}
}

func TestProviderTestUsesBuiltinBaseURL(t *testing.T) {
	s := quickTestOperatorServer(t)
	form := url.Values{"preset": {"openai"}, "baseURL": {"http://127.0.0.1:9"}, "key": {quickTestKey}}
	_, baseURL, preset, err := s.resolvePreset(form)
	if err != nil {
		t.Fatalf("resolvePreset: %v", err)
	}
	if preset.Name != "openai" || baseURL != "https://api.openai.com/v1" {
		t.Fatalf("resolved %q at %q, want the builtin endpoint", preset.Name, baseURL)
	}
}

func TestProviderQuickHidesOperatorOnlyPresetsForTenants(t *testing.T) {
	tenant, _, _ := newTenantServer(t, nil)
	body := get(t, tenant, "/config", nil).Body.String()
	if !strings.Contains(body, `value="openai"`) {
		t.Fatalf("the tenant quick card is missing the openai preset: %s", body)
	}
	if strings.Contains(body, `value="ollama-local"`) {
		t.Fatalf("the tenant quick card exposes the operator-only preset: %s", body)
	}
	operator := quickTestOperatorServer(t)
	operatorBody := quickTestGet(t, operator, "/config").Body.String()
	if !strings.Contains(operatorBody, `value="ollama-local"`) {
		t.Fatalf("the operator quick card is missing the local ollama preset: %s", operatorBody)
	}
}

func TestProviderQuickFieldsKeepTheKeyMasked(t *testing.T) {
	s := quickTestOperatorServer(t)
	rec := quickTestGet(t, s, "/config/providers/quick?preset=custom")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `type="password"`) {
		t.Fatalf("the key input is not masked: %s", body)
	}
	if !strings.Contains(body, `autocomplete="off"`) {
		t.Fatalf("the key input disables autocomplete: %s", body)
	}
	if !strings.Contains(body, `name="baseURL"`) || !strings.Contains(body, `name="name"`) {
		t.Fatalf("the custom preset is missing name or base URL fields: %s", body)
	}
	if strings.Contains(body, quickTestKey) {
		t.Fatalf("the fields leak the key: %s", body)
	}
}

func quickTestSave(t *testing.T, s *Server, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return configFormHeaders(t, s, "/config/providers/quick", form, loopbackAddr, map[string]string{"HX-Request": "true"})
}

func quickTestModelConfig(t *testing.T, s *Server) spec.ModelConfig {
	t.Helper()
	doc, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		t.Fatalf("modelconfig.Parse: %v", err)
	}
	return cfg
}

func TestProviderQuickSaveBuiltinStoresSecretAndPreference(t *testing.T) {
	s := quickTestOperatorServer(t)
	form := url.Values{"preset": {"openai"}, "key": {quickTestKey}, "model": {"gpt-5"}, "default": {"true"}}
	rec := quickTestSave(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Added OpenAI.") || !strings.Contains(body, "gpt-5 is first in the primary assignment") {
		t.Fatalf("response is missing the success message: %s", body)
	}
	if strings.Contains(body, quickTestKey) {
		t.Fatalf("the response leaks the key: %s", body)
	}
	secret, ok, err := s.opts.Settings.Secret(settings.ProviderSecretName("openai"))
	if err != nil {
		t.Fatalf("Secret: %v", err)
	}
	if !ok || secret != quickTestKey {
		t.Fatalf("stored secret = (%q, %v), want the posted key", secret, ok)
	}
	cfg := quickTestModelConfig(t, s)
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"openai/gpt-5"}) {
		t.Fatalf("primary = %v, want [openai/gpt-5]", got)
	}
	if _, ok := cfg.Providers["openai"]; ok {
		t.Fatalf("builtin preset wrote a providers entry: %+v", cfg.Providers)
	}
}

func TestProviderQuickSaveCustomAddsProviderEntry(t *testing.T) {
	s := quickTestOperatorServer(t)
	form := url.Values{"preset": {"custom"}, "name": {"mine"}, "baseURL": {"https://api.example.com/v1"}, "key": {quickTestKey}, "model": {"model-x"}, "default": {"true"}}
	rec := quickTestSave(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), quickTestKey) {
		t.Fatalf("the response leaks the key: %s", rec.Body.String())
	}
	cfg := quickTestModelConfig(t, s)
	provider, ok := cfg.Providers["mine"]
	if !ok || provider.BaseURL != "https://api.example.com/v1" {
		t.Fatalf("providers = %+v, want the custom base URL", cfg.Providers)
	}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"mine/model-x"}) {
		t.Fatalf("primary = %v, want [mine/model-x]", got)
	}
	secret, ok, err := s.opts.Settings.Secret(settings.ProviderSecretName("mine"))
	if err != nil || !ok || secret != quickTestKey {
		t.Fatalf("stored secret = (%q, %v, %v), want the posted key", secret, ok, err)
	}
}

func TestProviderQuickSaveCustomKeepsExistingFlags(t *testing.T) {
	s := quickTestOperatorServer(t)
	doc := []byte(`{"preferences":[],"providers":{"myprov":{"baseURL":"https://old.example.com/v1","tools":true,"apiKeyEnv":"MYPROV_KEY"}}}`)
	if err := s.opts.Settings.SetModelConfig(doc); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	form := url.Values{"preset": {"custom"}, "name": {"myprov"}, "baseURL": {"https://new.example.com/v1"}, "key": {quickTestKey}, "model": {"model-x"}, "default": {"true"}}
	rec := quickTestSave(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	cfg := quickTestModelConfig(t, s)
	provider, ok := cfg.Providers["myprov"]
	if !ok || provider.BaseURL != "https://new.example.com/v1" {
		t.Fatalf("providers = %+v, want the updated custom base URL", cfg.Providers)
	}
	if !provider.SupportsTools() {
		t.Fatalf("the save dropped tools: %+v", provider)
	}
	if provider.APIKeyEnv != "MYPROV_KEY" {
		t.Fatalf("the save dropped apiKeyEnv: %+v", provider)
	}
	if provider.SupportsJSONSchema() {
		t.Fatalf("the save invented jsonSchema: %+v", provider)
	}
}

func TestProviderQuickSaveTenantRejectsInternalBaseURL(t *testing.T) {
	s, store, _ := newTenantServer(t, func(o *Options) {
		o.Tenant.Egress = &base.NetPolicy{}
	})
	form := url.Values{"preset": {"custom"}, "name": {"private"}, "baseURL": {"http://127.0.0.1:9"}, "key": {quickTestKey}, "model": {"model-x"}, "default": {"true"}}
	rec := quickTestSave(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "private or internal address") {
		t.Fatalf("response is missing the egress refusal: %s", body)
	}
	if strings.Contains(body, quickTestKey) {
		t.Fatalf("the response leaks the key: %s", body)
	}
	if _, ok, err := store.Secret(settings.ProviderSecretName("private")); err != nil || ok {
		t.Fatalf("the rejected save wrote a secret: ok = %v, err = %v", ok, err)
	}
	cfg := quickTestModelConfig(t, s)
	if _, ok := cfg.Providers["private"]; ok {
		t.Fatalf("the rejected save wrote a provider: %+v", cfg.Providers)
	}
}

func TestProviderQuickSavePreservesUnknownKeys(t *testing.T) {
	s := quickTestOperatorServer(t)
	if err := s.opts.Settings.SetModelConfig([]byte(`{"preferences":["zai/glm-5"],"skills":{"mode":"auto"}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	form := url.Values{"preset": {"custom"}, "name": {"extra"}, "baseURL": {"https://api.example.com/v1"}, "key": {quickTestKey}, "model": {"m2"}, "default": {"true"}}
	rec := quickTestSave(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	doc, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if !strings.Contains(string(doc), `"skills"`) {
		t.Fatalf("the save dropped an unrelated key: %s", doc)
	}
	cfg := quickTestModelConfig(t, s)
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"extra/m2", "zai/glm-5"}) {
		t.Fatalf("primary = %v, want [extra/m2 zai/glm-5]", got)
	}
}

func TestProviderQuickSaveWithoutHXRedirects(t *testing.T) {
	s := quickTestOperatorServer(t)
	form := url.Values{"preset": {"openai"}, "key": {quickTestKey}}
	rec := configForm(t, s, "/config/providers/quick", form, loopbackAddr)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if strings.Contains(rec.Body.String(), quickTestKey) {
		t.Fatalf("the redirect leaks the key: %s", rec.Body.String())
	}
}

func TestProviderQuickSaveRequiresAKey(t *testing.T) {
	s := quickTestOperatorServer(t)
	form := url.Values{"preset": {"openai"}, "model": {"gpt-5"}, "default": {"true"}}
	rec := quickTestSave(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Paste the provider key first.") {
		t.Fatalf("response is missing the key requirement: %s", rec.Body.String())
	}
	if _, ok, err := s.opts.Settings.Secret(settings.ProviderSecretName("openai")); err != nil || ok {
		t.Fatalf("the rejected save wrote a secret: ok = %v, err = %v", ok, err)
	}
}

func TestProviderQuickSaveTenantAllowsGuardedEndpoint(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(fake.Close)
	s, store, _ := newTenantServer(t, func(o *Options) {
		o.Tenant.Egress = &base.NetPolicy{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}
	})
	form := url.Values{"preset": {"custom"}, "name": {"local"}, "baseURL": {fake.URL}, "key": {quickTestKey}, "model": {"model-x"}, "default": {"true"}}
	rec := quickTestSave(t, s, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), quickTestKey) {
		t.Fatalf("the response leaks the key: %s", rec.Body.String())
	}
	cfg := quickTestModelConfig(t, s)
	if provider, ok := cfg.Providers["local"]; !ok || provider.BaseURL != fake.URL {
		t.Fatalf("providers = %+v, want the tenant provider", cfg.Providers)
	}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"local/model-x"}) {
		t.Fatalf("primary = %v, want [local/model-x]", got)
	}
	if secret, ok, err := store.Secret(settings.ProviderSecretName("local")); err != nil || !ok || secret != quickTestKey {
		t.Fatalf("stored secret = (%q, %v, %v), want the posted key", secret, ok, err)
	}
}

func TestProviderQuickCardSharesOneFormWithSave(t *testing.T) {
	s := quickTestOperatorServer(t)
	body := quickTestGet(t, s, "/config").Body.String()
	form := strings.Index(body, `hx-post="/config/providers/test"`)
	result := strings.Index(body, `id="quick-provider-result"`)
	save := strings.Index(body, `hx-post="/config/providers/quick"`)
	end := strings.Index(body[form:], "</form>")
	if form < 0 || result < 0 || save < 0 || end < 0 {
		t.Fatalf("the quick card is missing the save form: %s", body)
	}
	if !(form < result && result < save && save < form+end) {
		t.Fatalf("the test result and save button are not inside the shared form: %s", body)
	}
}

func TestMarkRefreshPrunesStaleTokens(t *testing.T) {
	p := &OIDCProvider{refreshes: make(map[string]time.Time)}
	now := time.Unix(1_000_000, 0)
	for i := range 100 {
		if !p.markRefresh(fmt.Sprintf("token-%d", i), now) {
			t.Fatalf("markRefresh rejected a fresh token %d", i)
		}
		now = now.Add(refreshCooldown)
	}
	if len(p.refreshes) != 1 {
		t.Fatalf("refreshes = %d, want 1", len(p.refreshes))
	}
	if _, ok := p.refreshes["token-99"]; !ok {
		t.Fatal("the newest refresh was pruned")
	}
	if p.markRefresh("token-99", now.Add(-time.Second)) {
		t.Fatal("markRefresh accepted a token inside the cooldown")
	}
}

func TestValidateKeepsIssuerTrailingSlash(t *testing.T) {
	cfg, err := OIDCConfig{Issuer: " https://idp.example/app/ ", ClientID: "id", RedirectURL: "https://rp.example/auth/callback"}.validate()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Issuer != "https://idp.example/app/" {
		t.Fatalf("issuer = %q", cfg.Issuer)
	}
}
