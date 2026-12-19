package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type secretSourceStub struct{}

func (secretSourceStub) Secret(string) (string, bool, error) { return "", false, nil }

type accountSourceStub struct {
	keys     map[string]string
	accounts map[string][]string
}

func (s *accountSourceStub) Secret(name string) (string, bool, error) {
	value, ok := s.keys[name]
	return value, ok, nil
}

func (s *accountSourceStub) APIKey(ctx context.Context, provider string) (string, error) {
	cred, err := s.Credential(ctx, provider, "")
	return cred.Key, err
}

func (s *accountSourceStub) Accounts(provider string) ([]string, error) {
	return s.accounts[provider], nil
}

func (s *accountSourceStub) Credential(_ context.Context, provider, account string) (llm.Credential, error) {
	if account == "" {
		account = "default"
	}
	value, ok := s.keys[settings.AccountSecretName(provider, account)]
	if !ok {
		return llm.Credential{}, llm.ErrNoKey
	}
	return llm.Credential{Key: value, Account: account}, nil
}

// secretAnswerer types value into every secret prompt and counts them.
type secretAnswerer struct {
	mu    sync.Mutex
	host  *Host
	value string
	asked int
}

func (a *secretAnswerer) sink(event HostEvent) {
	request, ok := event.Data.(uiRequest)
	if event.Type != EventUIRequest || !ok || request.Kind != "secret" {
		return
	}
	a.mu.Lock()
	a.asked++
	host, value := a.host, a.value
	a.mu.Unlock()
	if err := host.RespondUI(request.RequestID, value, true); err != nil {
		panic(err)
	}
}

func vaultFixture(t *testing.T, value string) (*secrets.Keeper, *secretAnswerer) {
	t.Helper()
	answers := &secretAnswerer{value: value}
	f := newFixture(t, func(opts *Options) { opts.HasUI = true; opts.Events = answers.sink })
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	return f.host.vault, answers
}

func TestVaultAsksOnceAndRedactsTheValue(t *testing.T) {
	vault, answers := vaultFixture(t, "s3cr3t-pass")
	for range 2 {
		if err := vault.Ask(t.Context(), "db_password", "log in to the replica"); err != nil {
			t.Fatal(err)
		}
	}
	if answers.asked != 1 {
		t.Fatalf("asked %d times, want once per session", answers.asked)
	}
	got := vault.Redact("psql: password s3cr3t-pass rejected")
	if strings.Contains(got, "s3cr3t-pass") || !strings.Contains(got, secrets.Placeholder("db_password")) {
		t.Fatalf("Redact = %q", got)
	}
}

func TestVaultTakesASecretFromTheEnvironmentWithoutAsking(t *testing.T) {
	t.Setenv("ENDMIN_SECRET_API_TOKEN", "token-from-env")
	vault, answers := vaultFixture(t, "unused")
	if err := vault.Ask(t.Context(), "api_token", "call the API"); err != nil {
		t.Fatal(err)
	}
	if value, ok := vault.Value("api_token"); !ok || value != "token-from-env" || answers.asked != 0 {
		t.Fatalf("Value = %q %v, asked %d", value, ok, answers.asked)
	}
}

func TestVaultProtectsEveryAccountAndTheLegacySecret(t *testing.T) {
	source := &accountSourceStub{
		keys: map[string]string{
			settings.ProviderSecretName("ollama-cloud"): "legacy-ollama-value",
			settings.AccountSecretName("zai", "work"):   "work-zai-value",
			settings.AccountSecretName("zai", "me"):     "me-zai-value",
		},
		accounts: map[string][]string{"zai": {"default", "work", "me"}},
	}
	f := newFixture(t, func(opts *Options) { opts.Secrets = source })
	got := f.host.vault.Redact("a legacy-ollama-value b work-zai-value c me-zai-value")
	for _, secret := range []string{"legacy-ollama-value", "work-zai-value", "me-zai-value"} {
		if strings.Contains(got, secret) {
			t.Fatalf("Redact = %q, want %q hidden", got, secret)
		}
	}
	if !strings.Contains(got, secrets.Placeholder("ollama_cloud_api_key")) || !strings.Contains(got, secrets.Placeholder("zai_api_key")) {
		t.Fatalf("Redact = %q, want the provider placeholders", got)
	}
}

func TestVaultRejectsValuesItCannotRedactSafely(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  error
	}{{"abc", secrets.ErrSecretShort}, {"two\nlines", secrets.ErrSecretNewline}} {
		vault, _ := vaultFixture(t, tc.value)
		if err := vault.Ask(t.Context(), "pw", "test"); !errors.Is(err, tc.want) {
			t.Fatalf("Ask(%q) err = %v, want %v", tc.value, err, tc.want)
		}
		if _, ok := vault.Value("pw"); ok {
			t.Fatalf("the rejected value %q was kept", tc.value)
		}
	}
	vault, _ := vaultFixture(t, "fine-value")
	if err := vault.Ask(t.Context(), "bad name!", "test"); !errors.Is(err, secrets.ErrSecretName) {
		t.Fatalf("Ask with a bad name err = %v", err)
	}
}
