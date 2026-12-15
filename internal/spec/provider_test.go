package spec_test

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"strings"
	"testing"
)

func TestBuiltinProviders(t *testing.T) {
	cfg := spec.ModelConfig{}
	for _, name := range []string{
		spec.ProviderZAI,
		spec.ProviderOllamaCloud,
		spec.ProviderOpenCodeGo,
		spec.ProviderOpenAI,
		spec.ProviderDeepSeek,
		spec.ProviderOpenRouter,
	} {
		provider, ok := cfg.Provider(name)
		if !ok {
			t.Fatalf("Provider(%q) is missing", name)
		}
		if !strings.HasPrefix(provider.BaseURL, "https://") {
			t.Errorf("Provider(%q).BaseURL = %q", name, provider.BaseURL)
		}
		if !provider.SupportsTools() {
			t.Errorf("Provider(%q) must support tools", name)
		}
		if provider.APIKeyEnv == "" {
			t.Errorf("Provider(%q) has no API key env", name)
		}
	}
	for _, name := range []string{"anthropic", "google", "unknown"} {
		if provider, ok := cfg.Provider(name); ok {
			t.Errorf("Provider(%q) = %+v, want absent", name, provider)
		}
	}
	// Antigravity is a provider like any other, so it answers the same
	// inventory questions its models do.
	provider, ok := cfg.Provider(spec.ProviderAntigravity)
	if !ok {
		t.Fatalf("Provider(%q) is missing", spec.ProviderAntigravity)
	}
	if provider.TransportKind() != spec.ProviderKindAntigravity || provider.Command == "" {
		t.Fatalf("the antigravity provider = %+v", provider)
	}
}

func TestConfiguredProvidersOverrideBuiltins(t *testing.T) {
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{
		spec.ProviderZAI: {BaseURL: "https://proxy.test/v1", APIKeyEnv: "PROXY_KEY"},
		"selfhosted":     {BaseURL: "http://127.0.0.1:8080/v1", Tools: spec.BoolPtr(true)},
	}}
	provider, ok := cfg.Provider(spec.ProviderZAI)
	if !ok {
		t.Fatal("the configured provider is absent")
	}
	if provider.BaseURL != "https://proxy.test/v1" || provider.APIKeyEnv != "PROXY_KEY" {
		t.Fatalf("provider = %+v, want the configured entry", provider)
	}
	if !provider.SupportsTools() {
		t.Fatal("a configured entry keeps the builtin capabilities it does not set")
	}
	if _, ok := cfg.Provider("selfhosted"); !ok {
		t.Fatal("the custom provider is absent")
	}
}

func TestProviderConfigLoadsFromFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"providers":{"proxy":{"baseURL":"https://proxy.test/v1","apiKeyEnv":"PROXY_KEY","tools":true,"jsonSchema":true}}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	provider, ok := cfg.Provider("proxy")
	if !ok {
		t.Fatal("the file provider is absent")
	}
	if provider.BaseURL != "https://proxy.test/v1" || !provider.SupportsJSONSchema() || !provider.SupportsTools() {
		t.Fatalf("provider = %+v", provider)
	}
	overridden, err := spec.LoadModelConfig(dir, []byte(`{"providers":{"proxy":{"baseURL":"https://other.test/v1"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	provider, _ = overridden.Provider("proxy")
	if provider.BaseURL != "https://other.test/v1" || provider.APIKeyEnv != "" {
		t.Fatalf("override provider = %+v, want the override layer whole", provider)
	}
	if _, ok := overridden.Provider(spec.ProviderOpenAI); !ok {
		t.Fatal("the builtin providers must stay available")
	}
}

func TestProviderValidation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		providers map[string]spec.Provider
		want      string
	}{
		{"valid", map[string]spec.Provider{"x": {BaseURL: "https://example.test/v1", APIKeyEnv: "X_KEY", Tools: spec.BoolPtr(true)}}, ""},
		{"bad scheme", map[string]spec.Provider{"x": {BaseURL: "ftp://example.test/v1"}}, "scheme \"ftp\" is not http or https"},
		{"no host", map[string]spec.Provider{"x": {BaseURL: "https:///v1"}}, "must name a host"},
		{"bad env", map[string]spec.Provider{"x": {APIKeyEnv: "not a name"}}, "is not an environment variable name"},
		{"slash in name", map[string]spec.Provider{"a/b": {}}, "must not contain a path separator"},
		{"blank name", map[string]spec.Provider{" ": {}}, "must not contain whitespace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (spec.ModelConfig{Providers: tc.providers}).Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Validate err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProviderConfigRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"providers":{"proxy":{"baseURL":"https://proxy.test/v1","unknown":true}}}`)
	_, err := spec.LoadModelConfig(dir, nil)
	if err == nil {
		t.Fatal("Load accepted an unknown provider field")
	}
	if !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("err = %v", err)
	}
}

func TestAPIKeyEnvName(t *testing.T) {
	for provider, want := range map[string]string{
		"zai":          "ZAI_API_KEY",
		"ollama-cloud": "OLLAMA_CLOUD_API_KEY",
		"opencode-go":  "OPENCODE_GO_API_KEY",
		"Mixed.Case":   "MIXED_CASE_API_KEY",
	} {
		if got := spec.APIKeyEnvName(provider); got != want {
			t.Errorf("APIKeyEnvName(%q) = %q, want %q", provider, got, want)
		}
	}
}
