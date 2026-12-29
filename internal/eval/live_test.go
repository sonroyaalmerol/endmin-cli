//go:build eval

package eval_test

import (
	"flag"
	"fmt"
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

	liveKeepStaleReads = flag.Bool("keep-stale-reads", false, "keep earlier reads of edited files in history")
)

type liveScenario struct {
	task   task
	window int
}

const (
	longPackages  = 8
	longFunctions = 120
	longWrong     = 71
)

// longScenario reads more source than its window holds, edits each file after
// reading it, and ends with a step that needs something from every file.
func longScenario() liveScenario {
	scored := task{
		name:   "long session",
		files:  map[string]string{},
		hidden: map[string]string{},
		prompt: "Each package p1 to p8 has one function whose body disagrees with its comment. The comments are right. Take the packages in order: read the whole source file with read_file, fix the function, and run the tests of the package before the next one. " +
			"Then add the package sum with func First(x int) int in sum/sum.go, which returns the sum of F0(x) of all eight packages. Run all tests.",
	}
	total := 0
	for i := 1; i <= longPackages; i++ {
		var source strings.Builder
		fmt.Fprintf(&source, "package p%d\n", i)
		for f := range longFunctions {
			times, plus := (f*7+i)%23+2, (f*5+i*3)%19+1
			body := plus
			if f == (longWrong+i*13)%longFunctions {
				body++
			}
			if f == 0 {
				total += 10*times + plus
			}
			fmt.Fprintf(&source, "\n// F%d multiplies x by %d and then adds %d.\nfunc F%d(x int) int { return x*%d + %d }\n", f, times, plus, f, times, body)
		}
		wrong := (longWrong + i*13) % longFunctions
		want := 10*((wrong*7+i)%23+2) + (wrong*5+i*3)%19 + 1
		dir := fmt.Sprintf("p%d/", i)
		scored.files[dir+"p.go"] = source.String()
		scored.files[dir+"p_test.go"] = fmt.Sprintf("package p%d\n\nimport \"testing\"\n\nfunc TestF1Grows(t *testing.T) {\n\tif F1(2) <= F1(1) {\n\t\tt.Fatal(F1(2))\n\t}\n}\n", i)
		scored.hidden[dir+"score_test.go"] = fmt.Sprintf("package p%d\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) {\n\tif got := F%d(10); got != %d {\n\t\tt.Fatal(got)\n\t}\n}\n", i, wrong, want)
	}
	scored.hidden["sum/score_test.go"] = fmt.Sprintf("package sum\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) {\n\tif got := First(10); got != %d {\n\t\tt.Fatal(got)\n\t}\n}\n", total)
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
		longScenario(),
	} {
		scenario.task.live = true
		for sample := range *liveSamples {
			t.Run(scenario.task.name, func(t *testing.T) {
				models := spec.ModelConfig{}
				if scenario.window > 0 {
					models.ContextWindows = map[string]int{*liveModel: scenario.window}
				}
				in := implementation{model: *liveModel, dir: repository(t, scenario.task.files), models: models, keys: keys, keepStaleReads: *liveKeepStaleReads}
				used, err := evaluate(t, in, scenario.task, caps{turns: *liveTurnCap, dollars: *liveCostCap, pricing: modelsdev.Live{}})
				ran = append(ran, scenario.task.name)
				totals := used.tally
				t.Logf("sample %d keep_stale_reads=%t elapsed %v, uncached input %d, output %d, tools %d, errors %d, duplicates %d, reads after compaction %d, compactions %d", sample+1, *liveKeepStaleReads, used.elapsed, totals.PromptTokens-totals.CacheReadTokens, totals.CompletionTokens, totals.ToolCalls, totals.ToolErrors, totals.DuplicateCalls, totals.RecoveryReads, len(used.compactions))
				for i, c := range used.compactions {
					t.Logf("compaction %d: trigger %s, tokens before %d after %d, messages before %d after %d", i+1, c.Trigger, c.TokensBefore, c.TokensAfter, c.MessagesBefore, c.MessagesAfter)
				}
				if err != nil {
					t.Fatalf("FAIL sample %d: %d turns, $%.4f, %v", sample+1, used.turns, used.cost, err)
				}
				passed++
				t.Logf("PASS sample %d: %d turns, $%.4f", sample+1, used.turns, used.cost)
			})
		}
	}
	t.Logf("score %d/%d for %s", passed, len(ran), *liveModel)
	t.Logf("ran: %s", strings.Join(ran, ", "))
}
