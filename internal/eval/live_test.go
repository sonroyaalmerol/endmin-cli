//go:build eval

package eval_test

import (
	"flag"
	"maps"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

var (
	liveModel    = flag.String("model", "", "provider/id of the model to evaluate")
	liveSamples  = flag.Int("samples", 1, "runs of each scenario")
	liveCostCap  = flag.Float64("cost-cap", 1, "US dollars one run may spend")
	liveTurnCap  = flag.Int("turn-cap", 30, "model calls one run may make")
	liveAgentDir = flag.String("agent-dir", "", "agent directory that holds saved API keys")
)

type liveScenario struct {
	task   task
	window int
}

func compactedScenario() liveScenario {
	scored := crossPackageTask
	scored.name = "forced compaction"
	scored.files = logs()
	maps.Copy(scored.files, crossPackageTask.files)
	scored.prompt = "First read every file under logs. " + crossPackageTask.prompt
	return liveScenario{task: scored, window: narrowWindow}
}

func TestLiveEvaluations(t *testing.T) {
	if *liveModel == "" {
		t.Skip("give -model=provider/id to run the live evaluations")
	}
	if *liveSamples < 1 || *liveTurnCap < 1 || *liveCostCap <= 0 {
		t.Fatal("want positive -samples, -turn-cap and -cost-cap")
	}
	backend, ref, err := agent.NewBackendRegistry(agent.BackendDeps{}).Resolve(*liveModel)
	if err != nil {
		t.Fatal(err)
	}
	if backend.Kind() == agent.KindACP {
		t.Fatalf("%s runs as an agent process, whose calls the turn and cost caps cannot count", *liveModel)
	}
	if price, known := modelsdev.Default().Info(ref.Provider, ref.ID); !known || price.CostIn <= 0 {
		t.Logf("%s has no known price, so only -turn-cap bounds its runs", *liveModel)
	}
	keys := llm.KeyResolver{AgentDir: *liveAgentDir}
	if *liveAgentDir != "" {
		saved, err := settings.Open(*liveAgentDir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testkit.Must(t, saved.Close()) })
		keys.Secrets = saved
	}
	offlineGo(t)
	t.Setenv("ENDMIN_DIR", t.TempDir())
	passed, ran := 0, []string{}
	for _, scenario := range []liveScenario{
		{task: crossPackageTask},
		{task: embeddedAssetTask},
		{task: regressionTask},
		{task: percentTask},
		{task: unavailableToolTask},
		{task: mixedLanguagesTask},
		compactedScenario(),
	} {
		scenario.task.live = true
		for sample := range *liveSamples {
			t.Run(scenario.task.name, func(t *testing.T) {
				models := spec.ModelConfig{}
				if scenario.window > 0 {
					models.ContextWindows = map[string]int{*liveModel: scenario.window}
				}
				in := implementation{model: *liveModel, dir: repository(t, scenario.task.files), models: models, keys: keys}
				used, err := evaluate(t, in, scenario.task, caps{turns: *liveTurnCap, dollars: *liveCostCap, pricing: modelsdev.Live{}})
				ran = append(ran, scenario.task.name)
				totals := used.tally
				t.Logf("sample %d elapsed %v, uncached input %d, output %d, tools %d, errors %d, duplicates %d, reads after compaction %d, compactions %d", sample+1, used.elapsed, totals.PromptTokens-totals.CacheReadTokens, totals.CompletionTokens, totals.ToolCalls, totals.ToolErrors, totals.DuplicateCalls, totals.RecoveryReads, used.compactions)
				if err != nil {
					t.Fatalf("FAIL sample %d: %d turns, $%.4f, %v", sample+1, used.turns, used.cost, err)
				}
				if scenario.window > 0 && used.compactions == 0 {
					t.Fatalf("FAIL sample %d: the model finished without a compaction", sample+1)
				}
				passed++
				t.Logf("PASS sample %d: %d turns, $%.4f", sample+1, used.turns, used.cost)
			})
		}
	}
	t.Logf("score %d/%d for %s", passed, len(ran), *liveModel)
	t.Logf("ran: %s", strings.Join(ran, ", "))
}
