package inventory_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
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

func TestCatalogMarksSourcesAndRunnability(t *testing.T) {
	set := inventory.NewSet(
		[]ports.Model{
			{Provider: "zai", ID: "glm-5", Name: "GLM-5"},
			{Provider: "ollama-cloud", ID: "kimi"},
		},
		nil,
		[]ports.Model{{ID: "gemini-4-hydrogen-low"}},
		nil,
	)
	entries := inventory.Catalog(set, inventory.APIRunnable(t.Context(), modelconfig.Config{}, stubKeys{"zai": "key"}))
	if len(entries) != 3 {
		t.Fatalf("catalog = %+v", entries)
	}
	if !entries[0].Runnable || entries[0].Label != "GLM-5" || entries[0].Source != inventory.SourceWorker || entries[0].Key != "zai/glm-5" {
		t.Fatalf("keyed entry = %+v", entries[0])
	}
	if entries[1].Runnable || !strings.Contains(entries[1].Reason, "no API key") || entries[1].Label != "ollama-cloud/kimi" {
		t.Fatalf("keyless entry = %+v", entries[1])
	}
	if entries[2].Source != inventory.SourceAgy || entries[2].Provider != modelconfig.DriverProvider || entries[2].Runnable {
		t.Fatalf("antigravity entry = %+v", entries[2])
	}
	everything := inventory.Catalog(set, nil)
	for _, entry := range everything {
		if !entry.Runnable || entry.Reason != "" {
			t.Fatalf("a nil predicate marks everything runnable: %+v", entry)
		}
	}
}

func TestProviderLabel(t *testing.T) {
	cases := map[string]string{
		"ollama-cloud": "Ollama Cloud",
		"zai":          "Z.ai",
		"open_code-go": "Open Code Go",
		"":             "",
	}
	for name, want := range cases {
		if got := inventory.ProviderLabel(name); got != want {
			t.Fatalf("ProviderLabel(%q) = %q, want %q", name, got, want)
		}
	}
}
