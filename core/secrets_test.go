package core

import (
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"strings"
	"sync"
	"testing"
)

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
