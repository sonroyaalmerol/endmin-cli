package app

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/modelrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/scoped"
)

func modelIDsOf(rows []modelrow.Row) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

func TestMergeModelsOrderAndDedupe(t *testing.T) {
	backend := []core.Model{
		{ID: "zai/next", Name: "Next"},
		{ID: "zai/next", Name: "Duplicate"},
		{ID: "foo", Name: "foo"},
	}
	catalog := []settings.ConfigModel{
		{ID: "zai/glm", Provider: "zai"},
		{ID: "openai/gpt", Provider: "openai"},
	}
	rows := mergeModels(backend, catalog, "zai/missing")
	want := []string{"zai/next", "openai/gpt", "zai/glm", "zai/missing"}
	if ids := modelIDsOf(rows); !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if rows[0].Name != "Next" {
		t.Fatalf("name = %q", rows[0].Name)
	}
	if !rows[len(rows)-1].Unavailable {
		t.Fatalf("pin row = %#v", rows[len(rows)-1])
	}
	for _, row := range rows {
		if row.Name == row.ID {
			t.Fatalf("row repeats the id in the name: %#v", row)
		}
	}
}

func TestAgyEffortVariantCountsAsItsListedModel(t *testing.T) {
	backend := []core.Model{{ID: "antigravity/gemini-4-neon", Efforts: []string{"low", "medium", "high"}}}
	rows := mergeModels(backend, nil, "antigravity/gemini-4-neon-medium")
	if len(rows) != 1 || rows[0].Unavailable {
		t.Fatalf("rows = %+v, want the pinned variant to match the listed model", rows)
	}
	items := scoped.AddItems(rows, spec.Home, []string{"antigravity/gemini-4-neon-medium", "antigravity/gemini-4-neon-high"}, modelEfforts(backend))
	if !items[0].Current || items[0].Value != "added · medium, high" {
		t.Fatalf("item = %+v, want it in the pool at medium and high", items[0])
	}
}
