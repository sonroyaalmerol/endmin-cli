package endmin_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// backendRunner adapts the worker's test runner to the narrow command runner
// the backend registry asks for, so agy discovery and worker execution stay
// deterministic without an agy binary on the machine.
type backendRunner struct{ runner endmin.Runner }

func (r backendRunner) Run(ctx context.Context, name string, args []string, cwd string, stdin string) (string, string, error) {
	result, err := r.runner.Run(ctx, name, args, endmin.RunOpts{Cwd: cwd, Timeout: time.Minute, MaxBuffer: 1 << 20}, nil)
	return result.Stdout, result.Stderr, err
}

// noAntigravityDeps wires the run registry with a policy that refuses every
// antigravity provider, the way core.WithoutAntigravity() does for a real run.
func noAntigravityDeps(e *workerEnv, models spec.ModelConfig) endmin.Deps {
	deps := e.deps(models)
	deps.Registry = agent.NewBackendRegistry(agent.BackendDeps{
		Config: deps.Config.Models,
		Policy: agent.BackendPolicy{DisableAntigravity: true},
		Runner: backendRunner{runner: e.runner},
	})
	return deps
}

func TestNoAntigravitySkipsTheAgyInventory(t *testing.T) {
	e := workerNewEnv(t)
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Reviewer: {"antigravity/gemini-x"},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	discover := endmin.NewDiscoverWorker(noAntigravityDeps(e, cfg))
	e.runner.Reset()
	_, err := discover.Execute(context.Background(), endmin.DiscoverParams{
		Prompt:      "Review the change",
		Stage:       "review",
		RunID:       runID,
		ReviewPaths: []string{"retry.go"},
	}, nil)
	if err == nil {
		t.Fatal("review with only an antigravity model succeeded")
	}
	if names := e.runner.Names(); slices.Contains(names, "agy") {
		t.Fatalf("agy ran with antigravity disabled: %v", names)
	}
}

func TestNoAntigravityRoutesToTheUserProvider(t *testing.T) {
	e := workerNewEnv(t)
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Reviewer: {"antigravity/gemini-x", "zai/glm-5.3-flash"},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	discover := endmin.NewDiscoverWorker(noAntigravityDeps(e, cfg))
	e.runner.Reset()
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	result, err := discover.Execute(context.Background(), endmin.DiscoverParams{
		Prompt:      "Review the change",
		ReviewPaths: []string{"retry.go"},
	}, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := result.Details["model"]; got != "zai/glm-5.3-flash" {
		t.Fatalf("selected model = %v, want the user provider", got)
	}
	if names := e.runner.Names(); slices.Contains(names, "agy") {
		t.Fatalf("agy ran with antigravity disabled: %v", names)
	}
}

func TestNoAntigravityRefusesTheAgyImplementer(t *testing.T) {
	e := workerNewEnv(t)
	e.runner.Reset()
	_, err := endmin.RunImplementer(context.Background(), e.runner, endmin.WorkerConfig{
		Registry: agent.NewBackendRegistry(agent.BackendDeps{
			Policy: agent.BackendPolicy{DisableAntigravity: true},
			Runner: backendRunner{runner: e.runner},
		}),
	}, nil, endmin.ImplementInput{
		Key:    "antigravity/gemini-x",
		Prompt: "prompt",
		Cwd:    e.repo,
	})
	if !errors.Is(err, spec.ErrAntigravityDisabled) {
		t.Fatalf("RunImplementer error = %v, want antigravity disabled", err)
	}
	if calls := e.runner.Calls(); len(calls) != 0 {
		t.Fatalf("runner calls = %+v, want none", calls)
	}
}
