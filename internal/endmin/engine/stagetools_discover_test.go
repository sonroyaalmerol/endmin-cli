package engine_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func TestResearchStageActivatesDiscoverWorker(t *testing.T) {
	e := newEnv(t)
	all, _ := engine.ToolSets(engine.Describe(modelconfig.Config{}))
	all = append(all, engine.NativeTools...)
	all = append(all, engine.ResearchWebTools...)
	all = append(all, engine.ResearchListTools...)
	slices.Sort(all)
	e.fake.SetAllTools(slices.Compact(all))
	e.startResearch(startPrompt)
	if !slices.Contains(e.activeTools(), worker.ToolDiscoverWorkerName) {
		t.Fatalf("Research active tools %v lack %q", e.activeTools(), worker.ToolDiscoverWorkerName)
	}
}
