package worker

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestWorkerCandidateGlobs(t *testing.T) {
	keys := []string{"opencode-go/kimi-k2.6", "ollama-cloud/kimi-k2.6", "ollama-cloud/glm-5"}
	for _, tt := range []struct{ prefs, want []string }{
		{[]string{"ollama-cloud/*"}, keys[1:]},
		{[]string{keys[1]}, keys[1:2]},
		{nil, keys},
		{[]string{"missing/*"}, keys},
	} {
		if got := workerCandidates(modelconfig.Router{WorkerCandidates: tt.prefs}, keys); !slices.Equal(got, tt.want) {
			t.Errorf("workerCandidates(%v)=%v, want %v", tt.prefs, got, tt.want)
		}
	}
}

func TestChainInventoryNotes(t *testing.T) {
	inv := inventory.NewSet([]ports.Model{{Provider: "ollama-cloud", ID: "glm-5"}, {Provider: "zai", ID: "glm-5"}}, nil, []ports.Model{{ID: "gemini-pro"}}, nil)
	cfg := modelconfig.Config{Roles: map[role.Role][]string{
		role.Scout:    {"zai/glm-5", "ollama-cloud/stale"},
		role.Reviewer: {"antigravity/gemini-*", "zai/glm-5", "ollama-cloud/stale"},
	}}
	for _, r := range []role.Role{role.Scout, role.Reviewer} {
		_, notes, missing := (&DiscoverWorker{}).chain(inv, cfg, r, "")
		if missing != nil || !slices.Contains(notes, "config: not in inventory (ignored): ollama-cloud/stale") || !slices.Contains(notes, "config: no ollama-cloud models in "+r.String()+" chain") || slices.Contains(notes, "config: no antigravity models in "+r.String()+" chain") {
			t.Fatalf("role=%s notes=%v missing=%v", r, notes, missing)
		}
	}
}
