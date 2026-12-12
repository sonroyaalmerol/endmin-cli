package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/netguard"
)

const quickTestKey = "sk-TESTSECRET123"

func quickTestOperatorServer(t *testing.T) *Server {
	t.Helper()
	s, _, _ := newTenantServer(t, func(o *Options) {
		o.Tenant.Egress = &netguard.Policy{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}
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
		o.Tenant.Egress = &netguard.Policy{}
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
	preset := providerPreset{ID: "anthropic", Label: "Anthropic (compatibility API)", Name: "anthropic", Tools: true, Suggest: []string{"claude-sonnet-4-5"}}
	result := s.providerTest(context.Background(), preset, fake.URL, quickTestKey)
	if !result.OK || result.Message != "Connected · 0 models" {
		t.Fatalf("fallback result = %+v", result)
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
