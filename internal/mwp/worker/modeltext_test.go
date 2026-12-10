package worker_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker/workertest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

const (
	plainAgyWorkerDescription = "Read-only worker. Models come from what Pi and the agy CLI list. Exploration and questions about committed source go to the fast quota-checked scout (the first model Pi lists with quota). Reviews (staged, or with reviewPaths, or an explicit Antigravity model) go to the best-value listed review model, chosen by the decider when one is configured, else the first model the agy CLI lists; the picker can offer the other listed review models for a scoped tracked diff."
	plainAgyModelParamDesc    = "Optional. A model Pi or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a Pi model. Review takes an Antigravity model or a Pi reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first model the agy CLI lists. An explicit Antigravity model or preferred reviewer makes a standalone call a review."
	plainAgyModelChoice       = "Use any Pi model (provider/id) for exploration; use an Antigravity model id (agy models) or any Pi model (provider/id) for review."
)

func (e *env) useModels(models modelconfig.Config) {
	e.t.Helper()
	e.useInventory(testPiInventory(), defaultAgyListing, models)
}

func (e *env) useInventory(pi []string, agy string, models modelconfig.Config) {
	e.t.Helper()
	e.fake.AvailableFn = listModels(pi...)
	e.set(func() { e.agyListing = agy })
	deps := e.deps(models, nil, nil)
	e.agy = worker.NewAgyWorker(deps)
	e.impl = worker.NewImplementWorker(deps)
}

func piModel(call workertest.Call) string {
	idx := slices.Index(call.Args, "--model")
	if idx < 0 || idx+1 >= len(call.Args) {
		return ""
	}
	return call.Args[idx+1]
}

func TestModelTextRendersWithoutPreferences(t *testing.T) {
	cfg := modelconfig.Config{}
	if got := worker.AgyWorkerDescription(cfg); got != plainAgyWorkerDescription {
		t.Fatalf("AgyWorkerDescription = %q\nwant %q", got, plainAgyWorkerDescription)
	}
	if got := worker.AgyModelParamDesc(cfg); got != plainAgyModelParamDesc {
		t.Fatalf("AgyModelParamDesc = %q\nwant %q", got, plainAgyModelParamDesc)
	}
	if got := worker.AgyModelChoiceText(cfg); got != plainAgyModelChoice {
		t.Fatalf("AgyModelChoiceText = %q\nwant %q", got, plainAgyModelChoice)
	}
	if got := worker.ReviewerWorkerName("prov/custom-reviewer"); got != "custom-reviewer reviewer" {
		t.Fatalf("ReviewerWorkerName = %q, want the model id", got)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
}

func TestModelTextRendersPreferences(t *testing.T) {
	cfg := modelconfig.Config{
		Scouts:      []string{"zai/custom-flash", "p/second"},
		Antigravity: []string{"gemini-x"},
		Reviewer:    []string{"prov/custom-reviewer"},
	}
	must(t, cfg.Validate())
	if got, want := worker.AgyWorkerDescription(cfg), "Read-only worker. Models come from what Pi and the agy CLI list. Exploration and questions about committed source go to the fast quota-checked scout (zai/custom-flash first, then the other preferred scouts). Reviews (staged, or with reviewPaths, or an explicit Antigravity model) go to the best-value listed review model, chosen by the decider when one is configured, else the first listed review preference (Antigravity gemini-x; reviewer prov/custom-reviewer); the picker can offer the other listed review models for a scoped tracked diff."; got != want {
		t.Fatalf("AgyWorkerDescription = %q\nwant %q", got, want)
	}
	if got, want := worker.AgyModelParamDesc(cfg), "Optional. A model Pi or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a Pi model (preferred: zai/custom-flash or p/second). Review takes an Antigravity model or a Pi reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first listed review preference (Antigravity gemini-x; reviewer prov/custom-reviewer). An explicit Antigravity model or preferred reviewer makes a standalone call a review."; got != want {
		t.Fatalf("AgyModelParamDesc = %q\nwant %q", got, want)
	}
	if got, want := worker.AgyModelChoiceText(cfg), "Use zai/custom-flash or p/second for exploration; use Antigravity gemini-x or the reviewer prov/custom-reviewer for review."; got != want {
		t.Fatalf("AgyModelChoiceText = %q\nwant %q", got, want)
	}

	cfg.Reviewer = nil
	if got, want := worker.AgyModelParamDesc(cfg), "Optional. A model Pi or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a Pi model (preferred: zai/custom-flash or p/second). Review takes an Antigravity model or a Pi reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first listed review preference (Antigravity gemini-x). An explicit Antigravity model or preferred reviewer makes a standalone call a review."; got != want {
		t.Fatalf("AgyModelParamDesc = %q\nwant %q", got, want)
	}
	if got, want := worker.AgyModelChoiceText(cfg), "Use zai/custom-flash or p/second for exploration; use Antigravity gemini-x or any Pi model (provider/id) for review."; got != want {
		t.Fatalf("AgyModelChoiceText = %q\nwant %q", got, want)
	}
}

func TestAgyWorkerCustomScout(t *testing.T) {
	e := newEnv(t)
	cfg := modelconfig.Config{Scouts: []string{"zai/custom-flash"}}
	e.useInventory([]string{"zai/custom-flash", "zai/glm-5.3-flash"}, defaultAgyListing, cfg)
	ctx := context.Background()

	forced, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the architecture", Model: "zai/custom-flash"}, nil)
	must(t, err)
	if forced.IsError || forced.Details["model"] != "zai/custom-flash" {
		t.Fatalf("forced = %+v", forced)
	}
	pi, _ := e.runner.Last()
	if pi.Name != "pi" || piModel(pi) != "zai/custom-flash" {
		t.Fatalf("pi argv = %q", pi.Args)
	}
	if len(e.promptLabels()) != 0 {
		t.Fatalf("a ready requested scout needs no picker: %q", e.promptLabels())
	}

	_, err = e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map", Model: "gemini-4-hydrogen-low", Stage: "discover"}, nil)
	expectResultError(t, worker.ToolResult{}, err, worker.AgyModelChoiceText(cfg))
	_, err = e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map", Model: "zai/custom-flash", Stage: "review", RunID: runID}, nil)
	expectResultError(t, worker.ToolResult{}, err, worker.AgyModelChoiceText(cfg))

	e.runner.Reset()
	unrequested, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the architecture"}, nil)
	must(t, err)
	if unrequested.Details["model"] != "zai/custom-flash" {
		t.Fatalf("unrequested = %+v", unrequested)
	}
	pi, _ = e.runner.Last()
	if piModel(pi) != "zai/custom-flash" {
		t.Fatalf("pi argv = %q", pi.Args)
	}
}

func TestAgyWorkerCustomTier(t *testing.T) {
	e := newEnv(t)
	e.set(func() { e.geminiRemaining = 0.8 })
	cfg := modelconfig.Config{Antigravity: []string{"gemini-x"}}
	e.useInventory(testPiInventory(), "gemini-x\tGemini X\ngemini-y\tGemini Y\n", cfg)
	e.stagedRun(true)
	ctx := context.Background()

	review, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Audit the retry logic", Model: "gemini-x"}, nil)
	must(t, err)
	if review.IsError || review.Details["model"] != "gemini-x" || review.Details["exitCode"] != 0 {
		t.Fatalf("review = %+v", review)
	}
	last, _ := e.runner.Last()
	if last.Name != "agy" || !slices.Equal(last.Args[:2], []string{"--model", "gemini-x"}) {
		t.Fatalf("agy argv = %q", last.Args)
	}

	_, err = e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map", Model: "gemini-x", Stage: "discover"}, nil)
	expectResultError(t, worker.ToolResult{}, err, worker.AgyModelChoiceText(cfg))
	e.runner.Reset()
	staged, err := e.agy.Execute(ctx, reviewParams("retry.go"), nil)
	must(t, err)
	if staged.IsError || staged.Details["model"] != "gemini-x" {
		t.Fatalf("a staged review without a model uses the first preferred tier: %+v", staged)
	}
	if calls := e.runner.Calls(); calls[len(calls)-1].Name != "agy" || !slices.Equal(calls[len(calls)-1].Args[:2], []string{"--model", "gemini-x"}) {
		t.Fatalf("agy argv = %q", calls[len(calls)-1].Args)
	}
}

func TestAgyWorkerCustomReviewer(t *testing.T) {
	e := newEnv(t)
	e.set(func() { e.geminiRemaining = 0 })
	cfg := modelconfig.Config{Antigravity: []string{"gemini-4-hydrogen-low", "gemini-4-carbon-medium"}, Reviewer: []string{"zai/custom-reviewer"}}
	e.useInventory(append([]string{"zai/custom-reviewer"}, testPiInventory()...), defaultAgyListing, cfg)
	ctx := context.Background()
	e.resetPrompts()
	e.runner.Reset()

	review, err := e.agy.Execute(ctx, standaloneParams(), nil)
	must(t, err)
	if review.IsError || review.Details["model"] != "zai/custom-reviewer" {
		t.Fatalf("review = %+v", review)
	}
	if prompts := e.promptLabels(); len(prompts) != 1 || !slices.Equal(labelsFrom(prompts[0]), []string{"zai/custom-reviewer", "Wait"}) {
		t.Fatalf("picker options = %q, want the custom reviewer and Wait", prompts)
	}
	pi, _ := e.runner.Last()
	if pi.Name != "pi" || piModel(pi) != "zai/custom-reviewer" {
		t.Fatalf("pi argv = %q", pi.Args)
	}

	e.set(func() {
		e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":" "}]}}`
	})
	quiet, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Audit the retry logic", Model: "zai/custom-reviewer"}, nil)
	must(t, err)
	if quiet.IsError || !strings.Contains(quiet.Text, "custom-reviewer reviewer returned no findings.") {
		t.Fatalf("quiet = %+v", quiet)
	}
}

func TestAgyWorkerRequestedModelMustBeListed(t *testing.T) {
	e := newEnv(t)
	e.useModels(modelconfig.Config{})
	ctx := context.Background()

	_, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map", Model: "zai/not-listed"}, nil)
	expectResultError(t, worker.ToolResult{}, err, `model "zai/not-listed" is not an available model. Available: Pi models zai/glm-5.3-flash, ollama-cloud/mimo-v2.6-flash, opencode-go/mimo-v2.6-flash, zai/glm-5.4, ollama-cloud/kimi-k2.7-code, or opencode-go/deepseek-v4.1-flash; Antigravity models gemini-4-hydrogen-low or gemini-4-carbon-medium.`)
	if calls := e.runner.Calls(); len(calls) != 0 {
		t.Fatalf("a rejected request must dispatch nothing: %+v", calls)
	}

	_, err = e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map", Model: "glm-5.3-flash"}, nil)
	must(t, err)
	pi, _ := e.runner.Last()
	if pi.Name != "pi" || piModel(pi) != "zai/glm-5.3-flash" {
		t.Fatalf("pi argv = %q", pi.Args)
	}
	e.useInventory(testPiInventory(), defaultAgyListing+"glm-5.3-flash\tAlso on agy\n", modelconfig.Config{})
	_, err = e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map", Model: "glm-5.3-flash"}, nil)
	expectResultError(t, worker.ToolResult{}, err, `model "glm-5.3-flash" matches several available models; name it as provider/id: zai/glm-5.3-flash or antigravity/glm-5.3-flash`)
}

func TestAgyWorkerWithoutPreferencesFollowsTheInventory(t *testing.T) {
	e := newEnv(t)
	e.useInventory([]string{"ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash"}, "gemini-x\tGemini X\n", modelconfig.Config{})
	e.stagedRun(true)
	ctx := context.Background()

	scout, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the architecture"}, nil)
	must(t, err)
	if scout.Details["model"] != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("without scout preferences the first listed Pi model runs: %+v", scout)
	}
	e.set(func() { e.geminiRemaining = 0.8 })
	review, err := e.agy.Execute(ctx, reviewParams("retry.go"), nil)
	must(t, err)
	if review.Details["model"] != "gemini-x" {
		t.Fatalf("without Antigravity preferences the first listed agy model reviews: %+v", review)
	}

	e.useInventory(nil, "", modelconfig.Config{})
	e.fake.AvailableFn = func(context.Context) ([]ports.Model, error) {
		return nil, errors.New("models.json: invalid")
	}
	_, err = e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the architecture"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "Pi could not list the research models: models.json: invalid")
}

func TestImplementWorkerCustomChain(t *testing.T) {
	e := newEnv(t)
	e.set(func() {
		e.geminiRemaining = 0.8
		e.zaiUsed = 100
	})
	cfg := modelconfig.Config{Implementers: []string{"zai/glm-5.4", "antigravity/gemini-4-carbon-medium"}}
	e.useModels(cfg)
	run := workflow.New(e.agentDir).RunDir("run-cstm1")
	write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(t, filepath.Join(run, "task.md"), "Fix retry\n")
	ctx := context.Background()

	e.runner.Reset()
	e.set(func() { e.zaiUsed = 50 })
	done, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-cstm1"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v, want the first configured implementer", done)
	}
	if names := e.runner.Names(); !slices.Equal(names, []string{"pi", "git"}) {
		t.Fatalf("commands = %v, want no Gemini check before the non-Antigravity implementer", names)
	}

	e.runner.Reset()
	e.set(func() {
		e.zaiUsed = 100
		e.geminiRemaining = 0
	})
	blocked, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-cstm1"}, nil)
	must(t, err)
	if !blocked.IsError || blocked.Details["model"] != nil {
		t.Fatalf("blocked = %+v", blocked)
	}
	notes, _ := blocked.Details["notes"].([]string)
	if len(notes) != 4 || notes[0] != "config: no ollama-cloud models in implementer chain" || notes[1] != "config: no opencode-go models in implementer chain" || !strings.HasPrefix(notes[2], "zai/glm-5.4: ") || !strings.HasPrefix(notes[3], "antigravity/gemini-4-carbon-medium: ") {
		t.Fatalf("notes = %q, want the configured order", notes)
	}
	if names := e.runner.Names(); !slices.Equal(names, []string{"agy"}) {
		t.Fatalf("commands = %v, want only the Gemini check after the depleted chain head", names)
	}

	runner := &workertest.Runner{}
	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return worker.Result{Code: 1, Killed: true}, nil
	}
	if _, err := worker.RunImplementer(ctx, runner, worker.Config{}, e.agentDir, "antigravity/gemini-x", "prompt", e.repo, nil); err != nil {
		t.Fatal(err)
	}
	call, _ := runner.Last()
	if call.Name != "agy" || !slices.Equal(call.Args, []string{"--model", "gemini-x", "--dangerously-skip-permissions", "--output-format", "stream-json", "--print-timeout", "2400s", "--print", "prompt"}) {
		t.Fatalf("an Antigravity key runs agy: %q", call.Args)
	}
}
