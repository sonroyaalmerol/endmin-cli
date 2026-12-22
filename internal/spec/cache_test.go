package spec_test

import (
	"strings"
	"testing"
	"time"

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

func TestExplicitCacheRetentionForIsEmptyWhenUnset(t *testing.T) {
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{"openai": {}}}
	for _, model := range []string{"openai/gpt-5", "zai/glm-5", "unknown/model", "gemini-3-pro"} {
		if got := cfg.ExplicitCacheRetentionFor(model); got != "" {
			t.Errorf("ExplicitCacheRetentionFor(%q) = %q, want empty", model, got)
		}
	}
}

func TestExplicitCacheRetentionForReturnsTheConfiguredValue(t *testing.T) {
	for _, value := range []string{spec.CacheRetentionShort, spec.CacheRetentionLong, spec.CacheRetentionNone} {
		cfg := spec.ModelConfig{Providers: map[string]spec.Provider{"openai": {CacheRetention: value}}}
		if got := cfg.ExplicitCacheRetentionFor("openai/gpt-5"); got != value {
			t.Errorf("ExplicitCacheRetentionFor(openai/gpt-5) = %q, want %q", got, value)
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

func TestCacheTTLForDefaultsOllamaCloudToThirtyMinutes(t *testing.T) {
	var cfg spec.ModelConfig
	// Measured: Ollama Cloud still served a cached prefix after 30 minutes
	// idle and had dropped it by 60.
	if got := cfg.CacheTTLFor(spec.ProviderOllamaCloud + "/deepseek-v4.1-flash"); got != 30*time.Minute {
		t.Fatalf("CacheTTLFor(ollama-cloud) = %v, want 30m from the builtin provider", got)
	}
	if got := cfg.CacheTTLFor("openai/gpt-5"); got != 0 {
		t.Fatalf("CacheTTLFor(openai) = %v, want 0 so the retention decides", got)
	}
	own := spec.ModelConfig{Providers: map[string]spec.Provider{spec.ProviderOllamaCloud: {CacheTTL: "10m"}}}
	if got := own.CacheTTLFor(spec.ProviderOllamaCloud + "/deepseek-v4.1-flash"); got != 10*time.Minute {
		t.Fatalf("CacheTTLFor with a configured 10m = %v, want the configured value over the builtin", got)
	}
}

func TestCacheTTLMustBeAPositiveDuration(t *testing.T) {
	for _, bad := range []string{"soon", "-5m", "0s"} {
		cfg := spec.ModelConfig{Providers: map[string]spec.Provider{"custom": {BaseURL: "https://example.com/v1", APIKeyEnv: "CUSTOM_API_KEY", CacheTTL: bad}}}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "cacheTTL") {
			t.Errorf("cacheTTL %q validated (%v); want an error naming cacheTTL", bad, err)
		}
	}
}
