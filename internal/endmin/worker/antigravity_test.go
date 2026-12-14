package worker_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agycatalog"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

// backendRunner adapts the worker's test runner to the narrow command runner
// the backend registry asks for, so agy discovery and worker execution stay
// deterministic without an agy binary on the machine.
type backendRunner struct{ runner worker.Runner }

func (r backendRunner) Run(ctx context.Context, name string, args []string, cwd string, stdin string) (string, string, error) {
	result, err := r.runner.Run(ctx, name, args, worker.RunOpts{Cwd: cwd, Timeout: time.Minute, MaxBuffer: 1 << 20}, nil)
	return result.Stdout, result.Stderr, err
}

// noAntigravityDeps wires the run registry with a policy that refuses every
// antigravity provider, the way core.WithoutAntigravity() does for a real run.
func noAntigravityDeps(e *env, models modelconfig.Config) worker.Deps {
	deps := e.deps(models)
	deps.Registry = backend.NewRegistry(backend.Deps{
		Config: deps.Config.Models,
		Policy: backend.Policy{DisableAntigravity: true},
		Runner: backendRunner{runner: e.runner},
	})
	return deps
}

func TestNoAntigravitySkipsTheAgyInventory(t *testing.T) {
	e := newEnv(t)
	cfg := modelconfig.Config{Roles: map[role.Role][]string{
		role.Reviewer: {"antigravity/gemini-x"},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	discover := worker.NewDiscoverWorker(noAntigravityDeps(e, cfg))
	e.runner.Reset()
	_, err := discover.Execute(context.Background(), worker.DiscoverParams{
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
	e := newEnv(t)
	cfg := modelconfig.Config{Roles: map[role.Role][]string{
		role.Reviewer: {"antigravity/gemini-x", "zai/glm-5.3-flash"},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	discover := worker.NewDiscoverWorker(noAntigravityDeps(e, cfg))
	e.runner.Reset()
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	result, err := discover.Execute(context.Background(), worker.DiscoverParams{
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
	e := newEnv(t)
	e.runner.Reset()
	_, err := worker.RunImplementer(context.Background(), e.runner, worker.Config{
		Registry: backend.NewRegistry(backend.Deps{
			Policy: backend.Policy{DisableAntigravity: true},
			Runner: backendRunner{runner: e.runner},
		}),
	}, nil, worker.ImplementInput{
		Key:    "antigravity/gemini-x",
		Prompt: "prompt",
		Cwd:    e.repo,
	})
	if !errors.Is(err, agycatalog.ErrAntigravityDisabled) {
		t.Fatalf("RunImplementer error = %v, want antigravity disabled", err)
	}
	if calls := e.runner.Calls(); len(calls) != 0 {
		t.Fatalf("runner calls = %+v, want none", calls)
	}
}
