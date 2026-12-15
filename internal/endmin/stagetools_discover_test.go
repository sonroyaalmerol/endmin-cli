package endmin_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestResearchStageActivatesDiscoverWorker(t *testing.T) {
	e := newEnv(t)
	all, _ := endmin.ToolSets(endmin.Describe(spec.ModelConfig{}))
	all = append(all, endmin.NativeTools...)
	all = append(all, endmin.ResearchWebTools...)
	all = append(all, endmin.ResearchListTools...)
	slices.Sort(all)
	e.fake.SetAllTools(slices.Compact(all))
	e.startResearch(startPrompt)
	if !slices.Contains(e.activeTools(), endmin.ToolDiscoverWorkerName) {
		t.Fatalf("Research active tools %v lack %q", e.activeTools(), endmin.ToolDiscoverWorkerName)
	}
}
