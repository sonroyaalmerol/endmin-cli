package router

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestOllamaCandidateNotes(t *testing.T) {
	keys := []string{"ollama-cloud/kimi-k2.6", "ollama-cloud/glm-5"}
	inv := inventory.NewSet([]ports.Model{{Provider: "ollama-cloud", ID: "kimi-k2.6"}, {Provider: "ollama-cloud", ID: "glm-5"}}, nil, nil, nil)
	for _, tt := range []struct {
		name string
		skip map[string]bool
		want []string
	}{
		{"skipped", map[string]bool{"ollama-cloud": true}, []string{"router: skipped this session after a quota failure (ollama-cloud): " + strings.Join(keys, ", "), DetailEveryProviderSkipped}},
		{"not ready", nil, []string{keys[0] + ": " + availability.DetailModelOrCredentialUnavailable, keys[1] + ": " + availability.DetailModelOrCredentialUnavailable}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := portstest.New(t.TempDir(), t.TempDir())
			fake.FindFn = func(string, string) (ports.ModelRef, bool) { return ports.ModelRef{}, false }
			cfg := modelconfig.Config{Roles: map[role.Role][]string{role.Implementer: {"ollama-cloud/*", "ollama-cloud/kimi-k3.1-pro"}}}
			choice, err := PickImplementerWith(context.Background(), cfg, inv, fake, nil, availability.Endpoints{}, tt.skip, nil, PickOptions{Router: func(_ context.Context, _, _ string, got []string) Decision {
				if !slices.Equal(got, keys) {
					t.Fatalf("router candidates=%v", got)
				}
				return Decision{Ranked: []Scored{{Key: keys[0]}, {Key: keys[1]}}}
			}})
			if err != nil || choice.Model != "" {
				t.Fatalf("choice=%+v err=%v", choice, err)
			}
			for _, want := range append(tt.want, "config: not in inventory (ignored): ollama-cloud/kimi-k3.1-pro") {
				if !slices.Contains(choice.Notes, want) {
					t.Errorf("notes=%v; missing %q", choice.Notes, want)
				}
			}
			if tt.skip != nil && choice.Notes[len(choice.Notes)-1] != DetailEveryProviderSkipped {
				t.Fatalf("notes=%v", choice.Notes)
			}
		})
	}
}

func TestSkippedProviderNoteOrderAndCap(t *testing.T) {
	inv := inventory.NewSet([]ports.Model{
		{Provider: "ollama-cloud", ID: "a"}, {Provider: "ollama-cloud", ID: "b"},
		{Provider: "ollama-cloud", ID: "c"}, {Provider: "ollama-cloud", ID: "d"},
		{Provider: "opencode-go", ID: "a"},
	}, nil, nil, nil)
	choice, err := PickImplementerWith(context.Background(), modelconfig.Config{}, inv, nil, nil, availability.Endpoints{}, map[string]bool{"ollama-cloud": true, "opencode-go": true}, nil, PickOptions{})
	want := []string{
		"router: skipped this session after a quota failure (ollama-cloud): ollama-cloud/a, ollama-cloud/b, ollama-cloud/c (+1 more)",
		"router: skipped this session after a quota failure (opencode-go): opencode-go/a",
		DetailEveryProviderSkipped,
	}
	if err != nil || !slices.Equal(choice.Notes, want) {
		t.Fatalf("notes=%v err=%v", choice.Notes, err)
	}
}
