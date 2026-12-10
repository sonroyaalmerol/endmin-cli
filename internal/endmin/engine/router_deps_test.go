package engine_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/router"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func writeSnapshot(t *testing.T, path string, snap router.Snapshot) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func uniform(v float64) map[string]float64 {
	out := map[string]float64{}
	for _, category := range []string{"reasoning", "coding", "long_agentic", "browser", "data_analysis", "research", "design"} {
		out[category] = v
	}
	return out
}

func TestEngineWiresTheRouterIntoTheWorkers(t *testing.T) {
	e := newEnv(t)
	snap := router.Snapshot{
		Release: "2025-06-01",
		Fetched: time.Now(),
		P10:     uniform(50),
		P90:     uniform(90),
		Models: map[string]map[string]float64{
			"gemini-4-carbon-medium": uniform(80),
			"glm-5.4":                uniform(60),
			"kimi-k2.7-code":         uniform(95),
			"glm-5.3-flash":          uniform(60),
			"mimo-v2.6-flash":        uniform(90),
		},
	}
	writeSnapshot(t, router.SnapshotPath(e.agentDir), snap)
	cfg := testPrefs()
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
	notes, _ := first.Details["router"].([]string)
	if first.IsError || first.Details["model"] != "ollama-cloud/kimi-k2.7-code" || len(notes) == 0 || !strings.HasPrefix(notes[0], "router[prior]: ollama-cloud/kimi-k2.7-code U=") {
		t.Fatalf("routed implement = %+v notes %q", first, notes)
	}
	second, err := routed.Execute(e.ctx, worker.ToolImplementWorkerName, "call-2", params, nil)
	must(t, err)
	notes, _ = second.Details["router"].([]string)
	if second.IsError || second.Details["model"] != "antigravity/gemini-4-carbon-medium" || !slices.Contains(notes, "router: retry 1; floor raised to 0.65; tier ceiling frontier; demoted ollama-cloud/kimi-k2.7-code") {
		t.Fatalf("the engine's shared escalator must demote the first model: %+v notes %q", second, notes)
	}

	scout, err := routed.Execute(e.ctx, worker.ToolAgyWorkerName, "call-3", json.RawMessage(`{"prompt":"Map the routed engine"}`), nil)
	must(t, err)
	notes, _ = scout.Details["router"].([]string)
	if scout.IsError || scout.Details["model"] != "opencode-go/mimo-v2.6-flash" || len(notes) == 0 || !strings.HasPrefix(notes[0], "router[classifier]: opencode-go/mimo-v2.6-flash U=") {
		t.Fatalf("routed discovery = %+v notes %q", scout, notes)
	}
	if deciderCalls != 1 {
		t.Fatalf("one decider call for the two implementer dispatches (prior skip) and one for discovery: %d", deciderCalls)
	}
	if len(e.fake.SetModels) != 0 {
		t.Fatalf("routing must never switch the primary model: %v", e.fake.SetModels)
	}

	plain, err := e.engine.Execute(e.ctx, worker.ToolImplementWorkerName, "call-4", params, nil)
	must(t, err)
	if _, routedOK := plain.Details["router"]; routedOK || !strings.HasPrefix(plain.Text, "Implementation by antigravity") {
		t.Fatalf("an engine without a router block must behave as before: %+v", plain)
	}
}
