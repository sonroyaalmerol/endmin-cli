package inventory_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestChainGlobsAndDiagnostics(t *testing.T) {
	inv := inventory.NewSet([]ports.Model{
		{Provider: "opencode-go", ID: "kimi-k2.6"},
		{Provider: "ollama-cloud", ID: "kimi-k2.6"},
		{Provider: "ollama-cloud", ID: "glm-5"},
	}, nil, []ports.Model{{ID: "gemini-pro"}, {ID: "gemini-flash"}}, nil)
	for _, tt := range []struct {
		name               string
		prefs, want, stale []string
		gap                bool
	}{
		{"glob", []string{"opencode-go/kimi-k2.6", "ollama-cloud/*"}, []string{"opencode-go/kimi-k2.6", "ollama-cloud/kimi-k2.6", "ollama-cloud/glm-5"}, nil, false},
		{"stale", []string{"opencode-go/kimi-k2.6", "ollama-cloud/kimi-k3.1-pro"}, []string{"opencode-go/kimi-k2.6"}, []string{"ollama-cloud/kimi-k3.1-pro"}, true},
		{"omitted", []string{"opencode-go/*"}, []string{"opencode-go/kimi-k2.6"}, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keys, missing := inv.Candidates(role.Implementer, tt.prefs)
			if missing != nil || !slices.Equal(keys, tt.want) || !slices.Equal(inv.Stale(tt.prefs, false), tt.stale) || inv.ProviderGap("ollama-cloud", keys) != tt.gap {
				t.Fatalf("keys=%v missing=%v stale=%v gap=%v", keys, missing, inv.Stale(tt.prefs, false), inv.ProviderGap("ollama-cloud", keys))
			}
			notes := inv.ChainNotes(role.Implementer, tt.prefs, keys, []string{"ollama-cloud"})
			if tt.gap != slices.Contains(notes, "config: no ollama-cloud models in implementer chain") {
				t.Fatalf("notes=%v", notes)
			}
		})
	}
	keys, missing := inv.AgyCandidates(role.Reviewer, []string{"gemini-*", "gemini-pro"})
	if missing != nil || !slices.Equal(keys, []string{"antigravity/gemini-pro", "antigravity/gemini-flash"}) || len(inv.Stale([]string{"gemini-*"}, true)) != 0 {
		t.Fatalf("bare globs: keys=%v missing=%v", keys, missing)
	}
	if notes := inv.ChainNotes(role.Implementer, nil, nil, []string{"ollama-cloud"}); len(notes) != 0 {
		t.Fatalf("default chain notes=%v", notes)
	}
}
