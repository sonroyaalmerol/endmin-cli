package modelconfig_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

func TestApplyGlobs(t *testing.T) {
	listed := []string{"opencode-go/kimi-k2.6", "ollama-cloud/kimi-k2.6", "ollama-cloud/glm-5"}
	for _, tt := range []struct {
		name               string
		prefs, want, stale []string
	}{
		{"empty", nil, listed, nil},
		{"expand", []string{"ollama-cloud/*", "opencode-go/*"}, []string{listed[1], listed[2], listed[0]}, nil},
		{"deduplicate", []string{listed[2], "ollama-cloud/*", listed[1]}, []string{listed[2], listed[1]}, nil},
		{"stale", []string{"missing/*", listed[0]}, listed[:1], []string{"missing/*"}},
		{"bare", []string{"gemini-*", "gemini-pro"}, nil, []string{"gemini-*", "gemini-pro"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, stale := modelconfig.Apply(tt.prefs, listed)
			if !slices.Equal(got, tt.want) || !slices.Equal(stale, tt.stale) {
				t.Fatalf("Apply = %v, %v; want %v, %v", got, stale, tt.want, tt.stale)
			}
		})
	}
	for _, tt := range []struct {
		pattern, key string
		want         bool
	}{
		{"ollama-cloud/*", listed[1], true},
		{"ollama-cloud/*", listed[0], false},
		{listed[0], listed[0], true},
		{"gemini-*", "gemini-pro", true},
		{"gemini-?", "gemini-x", false},
	} {
		if got := modelconfig.MatchKey(tt.pattern, tt.key); got != tt.want {
			t.Errorf("MatchKey(%q, %q) = %v", tt.pattern, tt.key, got)
		}
	}
}
