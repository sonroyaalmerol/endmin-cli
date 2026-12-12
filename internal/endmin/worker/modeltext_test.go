package worker_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	plainDiscoverWorkerDescription = "Read-only worker. Models come from the configured worker providers and what the agy CLI lists. Exploration and questions about committed source go to the fast quota-checked scout (the first configured worker model with quota). Reviews (staged, or with reviewPaths, or an explicit Antigravity model) go to the best-value listed review model, chosen by the decider when one is configured, else the first model the agy CLI lists; the picker can offer the other listed review models for a scoped tracked diff."
	plainDiscoverModelParamDesc    = "Optional. A model the worker inventory or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a worker model. Review takes an Antigravity model or a worker reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first model the agy CLI lists. An explicit Antigravity model or preferred reviewer makes a standalone call a review."
	plainDiscoverModelChoice       = "Use any configured worker model (provider/id) for exploration; use an Antigravity model id (agy models) or any configured worker model (provider/id) for review."
)

func (e *env) useModels(models modelconfig.Config) {
	e.t.Helper()
	e.useInventory(testPiInventory(), defaultAgyListing, models)
}

func (e *env) useInventory(keys []string, agy string, models modelconfig.Config) {
	e.t.Helper()
	e.fake.AvailableFn = listModels(keys...)
	e.set(func() { e.agyListing = agy })
	if models.Providers == nil {
		models.Providers = map[string]modelconfig.Provider{}
	}
	for _, key := range keys {
		provider, _, ok := strings.Cut(key, "/")
		if !ok || provider == "" {
			continue
		}
		if _, exists := models.Providers[provider]; !exists {
			models.Providers[provider] = modelconfig.Provider{Tools: true}
		}
	}
	deps := e.deps(models)
	e.discover = worker.NewDiscoverWorker(deps)
	e.impl = worker.NewImplementWorker(deps)
}

func TestModelTextRendersWithoutPreferences(t *testing.T) {
	cfg := modelconfig.Config{}
	if got := worker.DiscoverWorkerDescription(cfg); got != plainDiscoverWorkerDescription {
		t.Fatalf("DiscoverWorkerDescription = %q\nwant %q", got, plainDiscoverWorkerDescription)
	}
	if got := worker.DiscoverModelParamDesc(cfg); got != plainDiscoverModelParamDesc {
		t.Fatalf("DiscoverModelParamDesc = %q\nwant %q", got, plainDiscoverModelParamDesc)
	}
	if got := worker.DiscoverModelChoiceText(cfg); got != plainDiscoverModelChoice {
		t.Fatalf("DiscoverModelChoiceText = %q\nwant %q", got, plainDiscoverModelChoice)
	}
	if got := worker.ReviewerWorkerName("prov/custom-reviewer"); got != "custom-reviewer reviewer" {
		t.Fatalf("ReviewerWorkerName = %q, want the model id", got)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
}

func TestModelTextRendersPreferences(t *testing.T) {
	cfg := modelconfig.Config{Roles: map[role.Role][]string{
		role.Scout:    {"zai/custom-flash", "p/second"},
		role.Reviewer: {"antigravity/gemini-x", "prov/custom-reviewer"},
	}}
	must(t, cfg.Validate())
	if got, want := worker.DiscoverWorkerDescription(cfg), "Read-only worker. Models come from the configured worker providers and what the agy CLI lists. Exploration and questions about committed source go to the fast quota-checked scout (zai/custom-flash first, then the other preferred scouts). Reviews (staged, or with reviewPaths, or an explicit Antigravity model) go to the best-value listed review model, chosen by the decider when one is configured, else the first listed review preference (Antigravity gemini-x; reviewer prov/custom-reviewer); the picker can offer the other listed review models for a scoped tracked diff."; got != want {
		t.Fatalf("DiscoverWorkerDescription = %q\nwant %q", got, want)
	}
	if got, want := worker.DiscoverModelParamDesc(cfg), "Optional. A model the worker inventory or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a worker model (preferred: zai/custom-flash or p/second). Review takes an Antigravity model or a worker reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first listed review preference (Antigravity gemini-x; reviewer prov/custom-reviewer). An explicit Antigravity model or preferred reviewer makes a standalone call a review."; got != want {
		t.Fatalf("DiscoverModelParamDesc = %q\nwant %q", got, want)
	}
	if got, want := worker.DiscoverModelChoiceText(cfg), "Use zai/custom-flash or p/second for exploration; use Antigravity gemini-x or the reviewer prov/custom-reviewer for review."; got != want {
		t.Fatalf("DiscoverModelChoiceText = %q\nwant %q", got, want)
	}

	cfg.Roles[role.Reviewer] = []string{"antigravity/gemini-x"}
	if got, want := worker.DiscoverModelParamDesc(cfg), "Optional. A model the worker inventory or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a worker model (preferred: zai/custom-flash or p/second). Review takes an Antigravity model or a worker reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first listed review preference (Antigravity gemini-x). An explicit Antigravity model or preferred reviewer makes a standalone call a review."; got != want {
		t.Fatalf("DiscoverModelParamDesc = %q\nwant %q", got, want)
	}
	if got, want := worker.DiscoverModelChoiceText(cfg), "Use zai/custom-flash or p/second for exploration; use Antigravity gemini-x or any configured worker model (provider/id) for review."; got != want {
		t.Fatalf("DiscoverModelChoiceText = %q\nwant %q", got, want)
	}
}

func TestModelTextHidesReviewerWildcards(t *testing.T) {
	cfg := modelconfig.Config{Roles: map[role.Role][]string{
		role.Reviewer: {"antigravity/*", "*/*"},
	}}
	must(t, cfg.Validate())
	if got := worker.DiscoverWorkerDescription(cfg); got != plainDiscoverWorkerDescription {
		t.Fatalf("DiscoverWorkerDescription = %q\nwant no wildcard in %q", got, plainDiscoverWorkerDescription)
	}
	if got := worker.DiscoverModelParamDesc(cfg); got != plainDiscoverModelParamDesc {
		t.Fatalf("DiscoverModelParamDesc = %q\nwant no wildcard in %q", got, plainDiscoverModelParamDesc)
	}
	if got := worker.DiscoverModelChoiceText(cfg); got != plainDiscoverModelChoice {
		t.Fatalf("DiscoverModelChoiceText = %q\nwant no wildcard in %q", got, plainDiscoverModelChoice)
	}
}

func TestDiscoverWorkerCustomScout(t *testing.T) {
	e := newEnv(t)
	cfg := modelconfig.Config{Roles: map[role.Role][]string{role.Scout: {"zai/custom-flash"}}}
	e.useInventory([]string{"zai/custom-flash", "zai/glm-5.3-flash"}, defaultAgyListing, cfg)
	ctx := context.Background()

	forced, err := e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map the architecture", Model: "zai/custom-flash"}, nil)
	must(t, err)
	if forced.IsError || forced.Details["model"] != "zai/custom-flash" {
		t.Fatalf("forced = %+v", forced)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"custom-flash"}) {
		t.Fatalf("scout models = %q", models)
	}
	if len(e.promptLabels()) != 0 {
		t.Fatalf("a ready requested scout needs no picker: %q", e.promptLabels())
	}

	_, err = e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map", Model: "gemini-4-hydrogen-low", Stage: "discover"}, nil)
	expectResultError(t, worker.ToolResult{}, err, worker.DiscoverModelChoiceText(cfg))
	_, err = e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map", Model: "zai/custom-flash", Stage: "review", RunID: runID}, nil)
	expectResultError(t, worker.ToolResult{}, err, worker.DiscoverModelChoiceText(cfg))

	e.runner.Reset()
	e.resetLLM()
	unrequested, err := e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map the architecture"}, nil)
	must(t, err)
	if unrequested.Details["model"] != "zai/custom-flash" {
		t.Fatalf("unrequested = %+v", unrequested)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"custom-flash"}) {
		t.Fatalf("scout models = %q", models)
	}
}

func TestDiscoverWorkerCustomTier(t *testing.T) {
	e := newEnv(t)
	e.set(func() { e.geminiRemaining = 0.8 })
	cfg := modelconfig.Config{Roles: map[role.Role][]string{role.Reviewer: {"antigravity/gemini-x"}}}
	e.useInventory(testPiInventory(), "gemini-x\tGemini X\ngemini-y\tGemini Y\n", cfg)
	e.stagedRun(true)
	ctx := context.Background()

	review, err := e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Audit the retry logic", Model: "gemini-x"}, nil)
	must(t, err)
	if review.IsError || review.Details["model"] != "gemini-x" || review.Details["exitCode"] != 0 {
		t.Fatalf("review = %+v", review)
	}
	last, _ := e.runner.Last()
	if last.Name != "agy" || !slices.Equal(last.Args[:2], []string{"--model", "gemini-x"}) {
		t.Fatalf("agy argv = %q", last.Args)
	}

	_, err = e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map", Model: "gemini-x", Stage: "discover"}, nil)
	expectResultError(t, worker.ToolResult{}, err, worker.DiscoverModelChoiceText(cfg))
	e.runner.Reset()
	staged, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
	must(t, err)
	if staged.IsError || staged.Details["model"] != "gemini-x" {
		t.Fatalf("a staged review without a model uses the first preferred tier: %+v", staged)
	}
	if calls := e.runner.Calls(); calls[len(calls)-1].Name != "agy" || !slices.Equal(calls[len(calls)-1].Args[:2], []string{"--model", "gemini-x"}) {
		t.Fatalf("agy argv = %q", calls[len(calls)-1].Args)
	}
}

func TestDiscoverWorkerCustomReviewer(t *testing.T) {
	e := newEnv(t)
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	cfg := modelconfig.Config{Roles: map[role.Role][]string{role.Reviewer: {"antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium", "zai/custom-reviewer"}}}
	e.useInventory(append([]string{"zai/custom-reviewer"}, testPiInventory()...), defaultAgyListing, cfg)
	e.set(func() { e.failedReview = true })
	ctx := context.Background()
	e.resetPrompts()
	e.runner.Reset()

	review, err := e.discover.Execute(ctx, standaloneParams(), nil)
	must(t, err)
	if review.IsError || review.Details["model"] != "zai/custom-reviewer" {
		t.Fatalf("review = %+v", review)
	}
	if prompts := e.promptLabels(); len(prompts) != 0 {
		t.Fatalf("no picker is expected: %q", prompts)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"custom-reviewer"}) {
		t.Fatalf("reviewer models = %q", models)
	}

	e.set(func() {
		e.llmMarkdown = "## Verdict\napprove\n\n## Findings\nNo actionable findings.\n"
		e.failedReview = false
	})
	e.discover.ClearSkipped()
	e.resetLLM()
	quiet, err := e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Audit the retry logic", Model: "zai/custom-reviewer"}, nil)
	must(t, err)
	if quiet.IsError || quiet.Details["model"] != "zai/custom-reviewer" {
		t.Fatalf("quiet = %+v", quiet)
	}
}

func TestDiscoverWorkerRequestedModelMustBeListed(t *testing.T) {
	e := newEnv(t)
	e.useModels(endmintest.TestPrefs())
	ctx := context.Background()

	_, err := e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map", Model: "zai/not-listed"}, nil)
	expectResultError(t, worker.ToolResult{}, err, `model "zai/not-listed" is not an available model. Available: Worker models zai/glm-5.3-flash, zai/glm-5.4, ollama-cloud/mimo-v2.6-flash, opencode-go/mimo-v2.6-flash, ollama-cloud/kimi-k2.7-code, or opencode-go/deepseek-v4.1-flash; Antigravity models gemini-4-hydrogen-low or gemini-4-carbon-medium.`)
	if calls := e.runner.Calls(); len(calls) != 0 {
		t.Fatalf("a rejected request must dispatch nothing: %+v", calls)
	}

	e.resetLLM()
	_, err = e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map", Model: "glm-5.3-flash"}, nil)
	must(t, err)
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.3-flash"}) {
		t.Fatalf("scout models = %q", models)
	}
	e.useInventory(testPiInventory(), defaultAgyListing+"glm-5.3-flash\tAlso on agy\n", endmintest.TestPrefs())
	_, err = e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map", Model: "glm-5.3-flash"}, nil)
	expectResultError(t, worker.ToolResult{}, err, `model "glm-5.3-flash" matches several available models; name it as provider/id: zai/glm-5.3-flash or antigravity/glm-5.3-flash`)
}

func TestDiscoverWorkerWithoutPreferencesFollowsTheInventory(t *testing.T) {
	e := newEnv(t)
	e.useInventory([]string{"ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash"}, "gemini-x\tGemini X\n", modelconfig.Config{Roles: map[role.Role][]string{
		role.Scout:     {"ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash"},
		role.Reviewer:  {"antigravity/gemini-x", "zai/glm-5.4"},
		role.Compactor: {"zai/glm-5.3-flash"},
	}})
	e.stagedRun(true)
	ctx := context.Background()

	scout, err := e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map the architecture"}, nil)
	must(t, err)
	if scout.Details["model"] != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("without scout preferences the first listed worker model runs: %+v", scout)
	}
	e.set(func() { e.geminiRemaining = 0.8 })
	review, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
	must(t, err)
	if review.Details["model"] != "gemini-x" {
		t.Fatalf("without Antigravity preferences the first listed agy model reviews: %+v", review)
	}

	e.useInventory(nil, "", modelconfig.Config{})
	blocked, err := e.discover.Execute(ctx, worker.DiscoverParams{Prompt: "Map the architecture"}, nil)
	must(t, err)
	if !blocked.IsError || !strings.HasPrefix(blocked.Text, "No scout model is available right now (") {
		t.Fatalf("empty chain = %+v", blocked)
	}
}

func TestImplementWorkerCustomChain(t *testing.T) {
	e := newEnv(t)
	e.set(func() {
		e.geminiRemaining = 0.8
		e.zaiUsed = 100
	})
	cfg := modelconfig.Config{Roles: map[role.Role][]string{role.Implementer: {"zai/glm-5.4", "antigravity/gemini-4-carbon-medium"}}}
	e.useModels(cfg)
	store := workflow.New(e.agentDir)
	run := store.RunDir("run-cstm1")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	ctx := context.Background()

	e.runner.Reset()
	e.set(func() { e.zaiUsed = 50 })
	done, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-cstm1"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v, want the first configured implementer", done)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.4"}) {
		t.Fatalf("implementer models = %q", models)
	}

	e.t.Setenv(modelconfig.APIKeyEnvName("zai"), "")
	e.runner.Reset()
	blocked, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-cstm1"}, nil)
	must(t, err)
	if blocked.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("blocked = %+v, want the next configured model", blocked)
	}
	notes, _ := blocked.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "zai/glm-5.4: no API key") {
		t.Fatalf("notes = %q, want the configured order", notes)
	}
	if names := e.runner.Names(); len(names) != 2 || names[0] != "agy" || names[1] != "git" {
		t.Fatalf("commands = %v, want the Gemini implementer after the keyless chain head", names)
	}

	runner := &workertest.Runner{}
	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return worker.Result{Code: 1, Killed: true}, nil
	}
	if _, err := worker.RunImplementer(ctx, runner, worker.Config{}, nil, worker.ImplementInput{Key: "antigravity/gemini-x", Prompt: "prompt", Cwd: e.repo}); err != nil {
		t.Fatal(err)
	}
	call, _ := runner.Last()
	if call.Name != "agy" || !slices.Equal(call.Args[:7], []string{"--model", "gemini-x", "--dangerously-skip-permissions", "--output-format", "stream-json", "--print-timeout", "2400s"}) {
		t.Fatalf("an Antigravity key runs agy: %q", call.Args)
	}
}
