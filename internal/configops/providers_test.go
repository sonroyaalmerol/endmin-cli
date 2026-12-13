package configops_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func newTestService(t *testing.T) *configops.Service {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	return configops.New(store, t.TempDir(), t.TempDir(), nil)
}

func statusOf(t *testing.T, statuses []configops.ProviderStatus, name string) configops.ProviderStatus {
	t.Helper()
	for _, status := range statuses {
		if status.Name == name {
			return status
		}
	}
	t.Fatalf("provider %s is missing from %v", name, statuses)
	return configops.ProviderStatus{}
}

func TestLoginLogoutRoundTrip(t *testing.T) {
	s := newTestService(t)
	if err := s.Login("zai", "  sk-test-value  "); err != nil {
		t.Fatalf("Login: %v", err)
	}
	ok, hint := s.Store.SecretStatus(settings.ProviderSecretName("zai"))
	if !ok || hint == "" {
		t.Fatalf("stored secret = %v %q", ok, hint)
	}
	value, found, err := s.Store.Secret(settings.ProviderSecretName("zai"))
	if err != nil || !found || value != "sk-test-value" {
		t.Fatalf("secret = %q %v %v", value, found, err)
	}
	if err := s.Login("zai", "   "); err == nil {
		t.Fatal("Login accepted an empty key")
	}
	if err := s.Login("not-a-provider", "key"); err == nil {
		t.Fatal("Login accepted an unknown provider")
	}
	if err := s.Logout("zai"); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if ok, _ := s.Store.SecretStatus(settings.ProviderSecretName("zai")); ok {
		t.Fatal("Logout kept the secret")
	}
}

func TestStoredProviders(t *testing.T) {
	s := newTestService(t)
	if err := s.Login("zai", "one"); err != nil {
		t.Fatalf("Login zai: %v", err)
	}
	if err := s.Login("openai", "two"); err != nil {
		t.Fatalf("Login openai: %v", err)
	}
	names, err := s.StoredProviders()
	if err != nil {
		t.Fatalf("StoredProviders: %v", err)
	}
	if !slices.Equal(names, []string{"openai", "zai"}) {
		t.Fatalf("stored providers = %v", names)
	}
}

func TestProvidersReportSources(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	if err := store.SetSecret(settings.ProviderSecretName("zai"), "secret-value"); err != nil {
		t.Fatalf("set secret: %v", err)
	}
	agentDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(agentDir, "keys"), 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "keys", "deepseek"), []byte("file-key"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	s := configops.New(store, agentDir, t.TempDir(), nil)
	s.Getenv = func(name string) string {
		if name == "OPENAI_API_KEY" {
			return "env-key"
		}
		return ""
	}
	statuses, err := s.Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	cases := []struct {
		name   string
		source string
		env    string
	}{
		{"zai", "secret", "ZAI_API_KEY"},
		{"openai", "env", "OPENAI_API_KEY"},
		{"deepseek", "file", "DEEPSEEK_API_KEY"},
	}
	for _, tc := range cases {
		status := statusOf(t, statuses, tc.name)
		if status.Source != tc.source || !status.Configured {
			t.Fatalf("%s status = %+v, want source %s", tc.name, status, tc.source)
		}
		if status.EnvVar != tc.env {
			t.Fatalf("%s env = %q, want %q", tc.name, status.EnvVar, tc.env)
		}
	}
	if status := statusOf(t, statuses, "openrouter"); status.Configured || status.Source != "" {
		t.Fatalf("openrouter status = %+v, want unconfigured", status)
	}
	names := make([]string, 0, len(statuses))
	for _, status := range statuses {
		names = append(names, status.Name)
	}
	if !slices.IsSorted(names) {
		t.Fatalf("providers are not sorted: %v", names)
	}
}

func TestProvidersIncludeConfiguredProviders(t *testing.T) {
	s := newTestService(t)
	doc := `{"providers":{"proxy":{"baseURL":"https://proxy.test/v1","apiKeyEnv":"PROXY_KEY"}}}`
	if err := s.Store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatalf("set model config: %v", err)
	}
	s.Getenv = func(name string) string {
		if name == "PROXY_KEY" {
			return "value"
		}
		return ""
	}
	statuses, err := s.Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	status := statusOf(t, statuses, "proxy")
	if status.Source != "env" || status.EnvVar != "PROXY_KEY" {
		t.Fatalf("proxy status = %+v", status)
	}
}
