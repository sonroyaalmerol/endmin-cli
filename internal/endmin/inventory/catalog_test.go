package inventory_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

type stubKeys map[string]string

func (s stubKeys) APIKey(_ context.Context, provider string) (string, error) {
	if key := s[provider]; key != "" {
		return key, nil
	}
	return "", fmt.Errorf("%w: %s", llm.ErrNoKey, provider)
}

func TestAPIRunnableNeedsProviderAndKey(t *testing.T) {
	runnable := inventory.APIRunnable(t.Context(), modelconfig.Config{}, stubKeys{"zai": "key"})
	if ok, reason := runnable("zai/glm-5"); !ok || reason != "" {
		t.Fatalf("a keyed model is not runnable: %v %q", ok, reason)
	}
	ok, reason := runnable("ollama-cloud/glm-5")
	if ok || reason != "no API key (Settings → Providers → Ollama Cloud)" {
		t.Fatalf("a keyless model = %v %q", ok, reason)
	}
	for _, model := range []string{"antigravity/gemini-x", "zai/*", "zai"} {
		if ok, _ := runnable(model); ok {
			t.Fatalf("%q must not be runnable", model)
		}
	}
}

func TestAPIRunnableRejectsUnknownExcludedAndURLlessProviders(t *testing.T) {
	cfg := modelconfig.Config{
		Providers:        map[string]modelconfig.Provider{"local": {}},
		ExcludeProviders: []string{"zai"},
	}
	runnable := inventory.APIRunnable(t.Context(), cfg, stubKeys{"zai": "key", "local": "key", "nobody": "key"})
	cases := []struct {
		model string
		want  string
	}{
		{"zai/glm-5", "provider excluded (Settings → Providers → Z.ai)"},
		{"local/model", "no base URL (Settings → Providers → Local)"},
		{"nobody/model", "unknown provider (Settings → Providers → Nobody)"},
	}
	for _, tc := range cases {
		if ok, reason := runnable(tc.model); ok || reason != tc.want {
			t.Fatalf("%s = %v %q, want %q", tc.model, ok, reason, tc.want)
		}
	}
}

func TestAPIRunnableAcceptsBuiltinProviders(t *testing.T) {
	runnable := inventory.APIRunnable(t.Context(), modelconfig.Config{}, stubKeys{"ollama-cloud": "key"})
	if ok, reason := runnable("ollama-cloud/deepseek-v4.1-flash:1017"); !ok {
		t.Fatalf("builtin provider not runnable: %q", reason)
	}
}

func TestProviderLabel(t *testing.T) {
	cases := map[string]string{
		"ollama-cloud": "Ollama Cloud",
		"zai":          "Z.ai",
		"open_code-go": "Open Code Go",
		"antigravity":  "Antigravity",
		"":             "",
	}
	for name, want := range cases {
		if got := inventory.ProviderLabel(name); got != want {
			t.Fatalf("ProviderLabel(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestAPIRunnableRejectsNonAPITransportKinds(t *testing.T) {
	cfg := modelconfig.Config{Providers: map[string]modelconfig.Provider{
		"claude-agent": {Kind: modelconfig.ProviderKindACP, Command: "claude-code-acp"},
		"other-agy":    {Kind: modelconfig.ProviderKindAntigravity, Command: "agy"},
	}}
	keys := stubKeys{"claude-agent": "key", "other-agy": "key", "zai": "key"}
	runnable := inventory.APIRunnable(t.Context(), cfg, keys)
	for _, model := range []string{"claude-agent/sonnet", "other-agy/gemini-x"} {
		if ok, reason := runnable(model); ok || reason != "not an api model" {
			t.Fatalf("%s = %v %q, want a non-api rejection", model, ok, reason)
		}
	}
	// A provider that declares the API transport explicitly is still API.
	explicit := modelconfig.Config{Providers: map[string]modelconfig.Provider{
		"gateway": {Kind: modelconfig.ProviderKindAPI, BaseURL: "https://gateway.test/v1"},
	}}
	if ok, reason := inventory.APIRunnable(t.Context(), explicit, keys)("gateway/model"); ok {
		t.Fatalf("an api provider without a key must not be runnable: %q", reason)
	}
	withKey := stubKeys{"gateway": "key"}
	if ok, reason := inventory.APIRunnable(t.Context(), explicit, withKey)("gateway/model"); !ok {
		t.Fatalf("an explicit api provider with a key must be runnable: %q", reason)
	}
}
