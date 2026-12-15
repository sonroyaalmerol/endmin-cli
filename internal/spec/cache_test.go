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

func TestPromptCacheIsAssumedOnlyWhenConfigured(t *testing.T) {
	var cfg spec.ModelConfig
	// Ollama Cloud reports cached tokens, so it is observed, not assumed.
	if cfg.AssumesPromptCache(spec.ProviderOllamaCloud + "/glm-4.6") {
		t.Fatal("the builtin ollama-cloud provider assumes a prompt cache it reports")
	}
	on := spec.ModelConfig{Providers: map[string]spec.Provider{
		spec.ProviderOllamaCloud: {PromptCache: spec.BoolPtr(true)},
	}}
	if !on.AssumesPromptCache(spec.ProviderOllamaCloud + "/glm-4.6") {
		t.Fatal("an explicit promptCache true was ignored")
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
