package engine_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/router"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func TestEngineWiresTheRouterIntoTheDiscoverWorker(t *testing.T) {
	e := newEnv(t)
	snap := router.Snapshot{
		Release: "2025-06-01",
		Fetched: time.Now(),
		P10:     endmintest.Uniform(50),
		P90:     endmintest.Uniform(90),
		Models: map[string]map[string]float64{
			"gemini-4-carbon-medium": endmintest.Uniform(80),
			"glm-5.4":                endmintest.Uniform(60),
			"kimi-k2.7-code":         endmintest.Uniform(95),
			"glm-5.3-flash":          endmintest.Uniform(60),
			"mimo-v2.6-flash":        endmintest.Uniform(90),
		},
	}
	endmintest.WriteSnapshot(t, router.SnapshotPath(e.agentDir), snap)
	cfg := endmintest.TestPrefs()
	cfg.Router = &modelconfig.Router{Enabled: true, Decider: "zai/glm-5.3-flash"}
	deciderCalls := 0
	e.fake.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		deciderCalls++
		return ports.CompleteResponse{StopReason: "stop", Content: []ports.ContentBlock{{Type: "text", Text: `{"c":"reasoning","p":0.9}`}}}, nil
	}
	routed := engine.New(e.fake, e.runner, availability.DefaultDoer(), engine.Config{AgentDir: e.agentDir, Endpoints: e.endpoints, Models: e.withLLM(cfg)})
	e.set(func() { e.geminiRemaining = 0.8 })
	run := e.store.RunDir("run-escal")
	must(t, e.store.WriteFile(filepath.Join(run, "cwd.txt"), []byte(e.project+"\n"), 0o600))
	must(t, e.store.WriteFile(filepath.Join(run, "task.md"), []byte("Fix retry\n"), 0o600))
	params := json.RawMessage(`{"prompt":"Only step 1","runId":"run-escal"}`)

	first, err := routed.Execute(e.ctx, worker.ToolImplementWorkerName, "call-1", params, nil)
	must(t, err)
	if first.IsError || first.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("implement = %+v, want the configured chain head", first)
	}
	if _, routed := first.Details["router"]; routed {
		t.Fatalf("the implementer must not route: %+v", first)
	}
	second, err := routed.Execute(e.ctx, worker.ToolImplementWorkerName, "call-2", params, nil)
	must(t, err)
	if second.IsError || second.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("implement again = %+v", second)
	}

	scout, err := routed.Execute(e.ctx, worker.ToolDiscoverWorkerName, "call-3", json.RawMessage(`{"prompt":"Map the routed engine"}`), nil)
	must(t, err)
	notes, _ := scout.Details["router"].([]string)
	if scout.IsError || scout.Details["model"] != "opencode-go/mimo-v2.6-flash" || len(notes) == 0 || !strings.HasPrefix(notes[0], "router[classifier]: opencode-go/mimo-v2.6-flash U=") {
		t.Fatalf("routed discovery = %+v notes %q", scout, notes)
	}
	if deciderCalls != 1 {
		t.Fatalf("only the scout dispatch consults the decider: %d", deciderCalls)
	}
	if len(e.fake.SetModels) != 0 {
		t.Fatalf("routing must never switch the primary model: %v", e.fake.SetModels)
	}

	plain, err := e.engine.Execute(e.ctx, worker.ToolImplementWorkerName, "call-4", params, nil)
	must(t, err)
	if plain.IsError || plain.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("an engine without a router block must use the same chain: %+v", plain)
	}
}
