package spec_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestCacheRetentionForResolvesTheProvider(t *testing.T) {
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{
		"openai": {CacheRetention: spec.CacheRetentionLong},
	}}
	cases := []struct{ model, want string }{
		{"openai/gpt-5", spec.CacheRetentionLong},
		{"zai/glm-5", spec.CacheRetentionShort},
		{"unknown/model", spec.CacheRetentionShort},
		{"gemini-3-pro", spec.CacheRetentionShort},
	}
	for _, tc := range cases {
		if got := cfg.CacheRetentionFor(tc.model); got != tc.want {
			t.Errorf("CacheRetentionFor(%q) = %q, want %q", tc.model, got, tc.want)
		}
	}
}

func TestOllamaCloudAssumesAPromptCache(t *testing.T) {
	var cfg spec.ModelConfig
	if !cfg.AssumesPromptCache(spec.ProviderOllamaCloud + "/glm-4.6") {
		t.Fatal("the builtin ollama-cloud provider does not assume a prompt cache")
	}
	if cfg.AssumesPromptCache("openai/gpt-5") {
		t.Fatal("openai reports its cache and must not assume one")
	}
	off := spec.ModelConfig{Providers: map[string]spec.Provider{
		spec.ProviderOllamaCloud: {PromptCache: spec.BoolPtr(false)},
	}}
	if off.AssumesPromptCache(spec.ProviderOllamaCloud + "/glm-4.6") {
		t.Fatal("an explicit promptCache false did not override the builtin")
	}
}

func TestValidateRejectsAnUnknownCacheRetention(t *testing.T) {
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{"openai": {CacheRetention: "forever"}}}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "cacheRetention") {
		t.Fatalf("Validate() = %v, want a cacheRetention error", err)
	}
	for _, value := range []string{"", spec.CacheRetentionShort, spec.CacheRetentionLong, spec.CacheRetentionNone} {
		cfg.Providers["openai"] = spec.Provider{CacheRetention: value}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() with %q = %v", value, err)
		}
	}
}
