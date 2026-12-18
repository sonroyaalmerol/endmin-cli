package coding_test

import (
	"context"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const (
	plainDiscoverWorkerDescription = "Read-only worker. Models come from the configured worker providers and what the agy CLI lists. Exploration and questions about the source go to the fast quota-checked scout (the first configured worker model with quota), which reads the working tree only: no shell, Git, web or files outside the project, so do those yourself. Reviews (staged, or with reviewPaths, or an explicit Antigravity model) go to the best-value listed review model, chosen by the decider when one is configured, else the first model the agy CLI lists; the picker can offer the other listed review models for a scoped tracked diff."
	plainDiscoverModelParamDesc    = "Optional. A model the worker inventory or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a worker model. Review takes an Antigravity model or a worker reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first model the agy CLI lists. An explicit Antigravity model or preferred reviewer makes a standalone call a review."
	plainDiscoverModelChoice       = "Use any configured worker model (provider/id) for exploration; use an Antigravity model id (agy models) or any configured worker model (provider/id) for review."
)

func (e *workerEnv) useModels(models spec.ModelConfig) {
	e.t.Helper()
	e.useInventory(workerTestPiInventory(), defaultAgyListing, models)
}

func (e *workerEnv) useInventory(keys []string, agy string, models spec.ModelConfig) {
	e.t.Helper()
	e.fake.AvailableFn = workerListModels(keys...)
	e.set(func() { e.agyListing = agy })
	if models.Providers == nil {
		models.Providers = map[string]spec.Provider{}
	}
	for _, key := range keys {
		provider, _, ok := strings.Cut(key, "/")
		if !ok || provider == "" {
			continue
		}
		if _, exists := models.Providers[provider]; !exists {
			models.Providers[provider] = spec.Provider{Tools: spec.BoolPtr(true)}
		}
	}
	deps := e.deps(models)
	e.discover = coding.NewDiscoverWorker(deps)
	e.impl = coding.NewImplementWorker(deps)
}

func TestModelTextHidesReviewerWildcards(t *testing.T) {
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Reviewer: {"antigravity/*", "*/*"},
	}}
	workerMust(t, cfg.Validate())
	if got := coding.DiscoverWorkerDescription(cfg); got != plainDiscoverWorkerDescription {
		t.Fatalf("DiscoverWorkerDescription = %q\nwant no wildcard in %q", got, plainDiscoverWorkerDescription)
	}
	if got := coding.DiscoverModelParamDesc(cfg); got != plainDiscoverModelParamDesc {
		t.Fatalf("DiscoverModelParamDesc = %q\nwant no wildcard in %q", got, plainDiscoverModelParamDesc)
	}
	if got := coding.DiscoverModelChoiceText(cfg); got != plainDiscoverModelChoice {
		t.Fatalf("DiscoverModelChoiceText = %q\nwant no wildcard in %q", got, plainDiscoverModelChoice)
	}
}

func TestDiscoverWorkerRequestedModelMustBeListed(t *testing.T) {
	e := workerNewEnv(t)
	e.useModels(testkit.TestPrefs())
	ctx := context.Background()

	_, err := e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map", Model: "zai/not-listed"}, nil)
	expectResultError(t, adapter.ToolResult{}, err, `model "zai/not-listed" is not an available model. Available: Worker models zai/glm-5.3-flash, zai/glm-5.4, ollama-cloud/mimo-v2.6-flash, opencode-go/mimo-v2.6-flash, ollama-cloud/kimi-k2.7-code, or opencode-go/deepseek-v4.1-flash; Antigravity models gemini-4-hydrogen-low or gemini-4-carbon-medium.`)
	if calls := e.runner.Calls(); len(calls) != 0 {
		t.Fatalf("a rejected request must dispatch nothing: %+v", calls)
	}

	e.resetLLM()
	_, err = e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map", Model: "glm-5.3-flash"}, nil)
	workerMust(t, err)
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.3-flash"}) {
		t.Fatalf("scout models = %q", models)
	}
	e.useInventory(workerTestPiInventory(), defaultAgyListing+"glm-5.3-flash\tAlso on agy\n", testkit.TestPrefs())
	_, err = e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map", Model: "glm-5.3-flash"}, nil)
	expectResultError(t, adapter.ToolResult{}, err, `model "glm-5.3-flash" matches several available models; name it as provider/id: zai/glm-5.3-flash or antigravity/glm-5.3-flash`)
}

func TestDiscoverWorkerWithoutPreferencesFollowsTheInventory(t *testing.T) {
	e := workerNewEnv(t)
	e.useInventory([]string{"ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash"}, "gemini-x\tGemini X\n", spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Scout:     {"ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash"},
		spec.Reviewer:  {"antigravity/gemini-x", "zai/glm-5.4"},
		spec.Compactor: {"zai/glm-5.3-flash"},
	}})
	e.stagedRun(true)
	ctx := context.Background()

	scout, err := e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map the architecture"}, nil)
	workerMust(t, err)
	if scout.Details["model"] != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("without scout preferences the first listed worker model runs: %+v", scout)
	}
	review, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
	workerMust(t, err)
	if review.Details["model"] != "gemini-x" {
		t.Fatalf("without Antigravity preferences the first listed agy model reviews: %+v", review)
	}

	e.useInventory(nil, "", spec.ModelConfig{})
	blocked, err := e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map the architecture"}, nil)
	workerMust(t, err)
	if !blocked.IsError || !strings.HasPrefix(blocked.Text, "No scout model is available right now (") {
		t.Fatalf("empty chain = %+v", blocked)
	}
}

func TestImplementWorkerCustomChain(t *testing.T) {
	e := workerNewEnv(t)
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"zai/glm-5.4", "antigravity/gemini-4-carbon-medium"}}}
	e.useModels(cfg)
	store := workflow.New(e.agentDir, coding.Contracts())
	run := store.RunDir("run-cstm1")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	ctx := context.Background()

	e.runner.Reset()
	done, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "Only step 1", RunID: "run-cstm1"}, nil)
	workerMust(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v, want the first configured implementer", done)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.4"}) {
		t.Fatalf("implementer models = %q", models)
	}

	e.t.Setenv(spec.APIKeyEnvName("zai"), "")
	e.runner.Reset()
	blocked, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "Only step 1", RunID: "run-cstm1"}, nil)
	workerMust(t, err)
	if blocked.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("blocked = %+v, want the next configured model", blocked)
	}
	notes, _ := blocked.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "zai/glm-5.4: no API key") {
		t.Fatalf("notes = %q, want the configured order", notes)
	}
	if names := e.runner.Names(); !slices.Contains(names, "agy") {
		t.Fatalf("commands = %v, want the Gemini implementer after the keyless chain head", names)
	}

	runner := &Runner{}
	runner.Handler = func(Call) (adapter.Result, error) {
		return adapter.Result{Code: 1, Killed: true}, nil
	}
	killed, err := coding.RunImplementer(ctx, runner, coding.WorkerConfig{AgentLoop: agentLoop(runner)}, &llm.Client{}, coding.ImplementInput{Key: "antigravity/gemini-x", Prompt: "prompt", Cwd: e.repo, Feed: quietFeed("antigravity/gemini-x")})
	if !errors.Is(err, context.DeadlineExceeded) || killed.OK {
		t.Fatalf("a worker that ran out of time: %+v, %v", killed, err)
	}
	call, _ := runner.Last()
	if call.Name != "agy" || !slices.Equal(call.Args[:2], []string{"--model", "gemini-x"}) {
		t.Fatalf("an Antigravity key runs agy: %q", call.Args)
	}
}

func TestImplementWorkerMarksAPassWithNoModel(t *testing.T) {
	e := workerNewEnv(t)
	e.useModels(spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"zai/glm-5.4"}}})
	e.t.Setenv(spec.APIKeyEnvName("zai"), "")
	store := workflow.New(e.agentDir, coding.Contracts())
	run := store.RunDir("run-nomdl")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	res, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Only step 1", RunID: "run-nomdl"}, nil)
	workerMust(t, err)
	if !res.IsError || res.Details[coding.DetailNoModel] != true {
		t.Fatalf("res = %+v, want a failed pass marked as finding no model", res)
	}
}
