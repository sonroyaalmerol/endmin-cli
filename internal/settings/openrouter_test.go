package settings

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestOpenRouterSignInKeepsTheKeyItMakes(t *testing.T) {
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent map[string]string
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent["code"] != "the-code" || sent["code_verifier"] == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"key":"sk-or-made"}`))
	}))
	t.Cleanup(keys.Close)
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	login := &openRouterLogin{s: NewConfigService(store, t.TempDir(), t.TempDir(), nil), keys: keys.URL}
	link, err := login.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	page, _ := url.Parse(link)
	if page.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("link = %s", link)
	}
	back := page.Query().Get("callback_url")
	go func() {
		resp, err := http.Get(back + "?code=the-code")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	came, err := login.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := login.Complete(t.Context(), came); err != nil {
		t.Fatal(err)
	}
	if key, ok, err := store.Secret(ProviderSecretName("openrouter")); err != nil || !ok || key != "sk-or-made" {
		t.Fatalf("key = %q, %v, %v", key, ok, err)
	}
}

func TestOpenRouterSignInBoundToWorkStoresOnlyThatAccount(t *testing.T) {
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent map[string]string
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent["code"] != "the-code" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"key":"sk-or-work"}`))
	}))
	t.Cleanup(keys.Close)
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	login := (&openRouterLogin{s: NewConfigService(store, t.TempDir(), t.TempDir(), nil), keys: keys.URL}).For("work").(*openRouterLogin)
	link, err := login.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	page, _ := url.Parse(link)
	go func() {
		resp, err := http.Get(page.Query().Get("callback_url") + "?code=the-code")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	came, err := login.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := login.Complete(t.Context(), came); err != nil {
		t.Fatal(err)
	}
	if key, ok, err := store.Secret(AccountSecretName("openrouter", "work")); err != nil || !ok || key != "sk-or-work" {
		t.Fatalf("work key = %q, %v, %v, want sk-or-work", key, ok, err)
	}
	if _, ok, err := store.Secret(ProviderSecretName("openrouter")); err != nil || ok {
		t.Fatalf("default key = %v, %v, want absent", ok, err)
	}
}
