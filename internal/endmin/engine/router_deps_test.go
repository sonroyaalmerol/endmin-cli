package engine_test

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func TestEngineWalksTheConfiguredChains(t *testing.T) {
	e := newEnv(t)
	cfg := endmintest.TestPrefs()
	chained := engine.New(e.fake, e.runner, availability.DefaultDoer(), engine.Config{AgentDir: e.agentDir, Endpoints: e.endpoints, Models: e.withLLM(cfg)})
	e.set(func() { e.geminiRemaining = 0.8 })
	run := e.store.RunDir("run-escal")
	must(t, e.store.WriteFile(filepath.Join(run, "cwd.txt"), []byte(e.project+"\n"), 0o600))
	must(t, e.store.WriteFile(filepath.Join(run, "task.md"), []byte("Fix retry\n"), 0o600))
	params := json.RawMessage(`{"prompt":"Only step 1","runId":"run-escal"}`)

	first, err := chained.Execute(e.ctx, worker.ToolImplementWorkerName, "call-1", params, nil)
	must(t, err)
	if first.IsError || first.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("implement = %+v, want the configured chain head", first)
	}
	if _, routed := first.Details["router"]; routed {
		t.Fatalf("the implementer must not route: %+v", first)
	}
	second, err := chained.Execute(e.ctx, worker.ToolImplementWorkerName, "call-2", params, nil)
	must(t, err)
	if second.IsError || second.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("implement again = %+v", second)
	}

	scout, err := chained.Execute(e.ctx, worker.ToolDiscoverWorkerName, "call-3", json.RawMessage(`{"prompt":"Map the chained engine"}`), nil)
	must(t, err)
	if scout.IsError || scout.Details["model"] != "zai/glm-5.3-flash" {
		t.Fatalf("chained discovery = %+v, want the configured scout chain head", scout)
	}
	if _, routed := scout.Details["router"]; routed {
		t.Fatalf("the scout must not route: %+v", scout)
	}
	if len(e.fake.SetModels) != 0 {
		t.Fatalf("model picking must never switch the primary model: %v", e.fake.SetModels)
	}

	plain, err := e.engine.Execute(e.ctx, worker.ToolImplementWorkerName, "call-4", params, nil)
	must(t, err)
	if plain.IsError || plain.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("the default engine must use the same chain: %+v", plain)
	}
}
