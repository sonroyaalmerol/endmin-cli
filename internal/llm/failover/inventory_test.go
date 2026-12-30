package failover_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestStalePreferencesAreTheOnesNoListedModelMatches(t *testing.T) {
	inv := failover.NewModelSet([]spec.Model{
		{Provider: "opencode-go", ID: "kimi-k2.6"},
		{Provider: "ollama-cloud", ID: "glm-5"},
	}, nil, []spec.Model{{ID: "gemini-pro"}}, nil)
	for _, tt := range []struct {
		name        string
		prefs, want []string
		bare        bool
	}{
		{"glob", []string{"opencode-go/kimi-k2.6", "ollama-cloud/*"}, nil, false},
		{"unlisted", []string{"opencode-go/kimi-k2.6", "ollama-cloud/kimi-k3.1-pro"}, []string{"ollama-cloud/kimi-k3.1-pro"}, false},
		{"bare glob", []string{"gemini-*"}, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := inv.Stale(tt.prefs, tt.bare); !slices.Equal(got, tt.want) {
				t.Fatalf("Stale = %v, want %v", got, tt.want)
			}
		})
	}
}
