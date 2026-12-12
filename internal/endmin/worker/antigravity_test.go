package worker_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func noAntigravityDeps(e *env, models modelconfig.Config) worker.Deps {
	deps := e.deps(models, nil, nil)
	deps.NoAntigravity = true
	deps.Config.NoAntigravity = true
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
	_, err := worker.RunImplementer(context.Background(), e.runner, worker.Config{NoAntigravity: true}, nil, worker.ImplementInput{
		Key:    "antigravity/gemini-x",
		Prompt: "prompt",
		Cwd:    e.repo,
	})
	if !errors.Is(err, availability.ErrAntigravityDisabled) {
		t.Fatalf("RunImplementer error = %v, want antigravity disabled", err)
	}
	if calls := e.runner.Calls(); len(calls) != 0 {
		t.Fatalf("runner calls = %+v, want none", calls)
	}
}
