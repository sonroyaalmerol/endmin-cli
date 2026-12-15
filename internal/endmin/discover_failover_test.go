package endmin_test

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestDiscoverWorkerMaxTurnsAdvice(t *testing.T) {
	e := workerNewEnv(t)
	e.repo = workerInitRepo(t)
	e.fake.SetCwd(e.repo)
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	commitAll(t, e.repo)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = []string{"zai/glm-5.3-flash"}
	e.discover = endmin.NewDiscoverWorker(e.deps(cfg))
	e.llmScript = func(int, map[string]any) string {
		return testkit.LLMToolCall("call_read", "scout_read", `{"path":"retry.go","line":1,"limit":5}`)
	}
	scout, err := e.discover.Execute(context.Background(), endmin.DiscoverParams{Prompt: "Map the retry code"}, nil)
	workerMust(t, err)
	if !scout.IsError || !strings.Contains(scout.Text, "narrow the scope") {
		t.Fatalf("scout = %+v", scout)
	}
}

func TestDiscoverWorkerSkipsUnrunnableModels(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = []string{"nowhere/missing-model", "zai/glm-5.3-flash"}
	e.discover = endmin.NewDiscoverWorker(e.deps(cfg))
	e.runner.Reset()

	scout, err := e.discover.Execute(context.Background(), endmin.DiscoverParams{Prompt: "Map the retry code"}, nil)
	workerMust(t, err)
	if scout.IsError || scout.Details["model"] != "zai/glm-5.3-flash" {
		t.Fatalf("scout = %+v", scout)
	}
	notes, _ := scout.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "nowhere/missing-model: ") {
		t.Fatalf("notes = %q", notes)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.3-flash"}) {
		t.Fatalf("models = %q, want only the runnable chain head", models)
	}
}

func TestDiscoverWorkerFailsOverOnQuotaText(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Reviewer] = []string{"antigravity/gemini-4-hydrogen-low", "zai/glm-5.4"}
	e.discover = endmin.NewDiscoverWorker(e.deps(cfg))
	e.set(func() { e.failedReview = true })

	review, err := e.discover.Execute(context.Background(), reviewParams("retry.go"), nil)
	workerMust(t, err)
	if review.IsError || review.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("review = %+v", review)
	}
	notes, _ := review.Details["notes"].([]string)
	if !slices.Equal(notes, []string{"antigravity/gemini-4-hydrogen-low: quota exhausted"}) {
		t.Fatalf("notes = %q", notes)
	}
}

func TestDiscoverWorkerStopsOnUnclassifiedFailure(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = []string{"zai/glm-5.3-flash", "ollama-cloud/mimo-v2.6-flash"}
	e.discover = endmin.NewDiscoverWorker(e.deps(cfg))
	e.set(func() { e.llmStatus = http.StatusTeapot })

	stopped, err := e.discover.Execute(context.Background(), endmin.DiscoverParams{Prompt: "Map the retry code"}, nil)
	workerMust(t, err)
	if !stopped.IsError || !strings.Contains(stopped.Text, "refused") {
		t.Fatalf("stopped = %+v", stopped)
	}
	if models := e.llmModels(); len(models) != 1 {
		t.Fatalf("models = %q, want only the first model tried", models)
	}
}

func TestDiscoverWorkerExhaustedChain(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = []string{"nowhere/one", "nowhere/two"}
	e.discover = endmin.NewDiscoverWorker(e.deps(cfg))

	blocked, err := e.discover.Execute(context.Background(), endmin.DiscoverParams{Prompt: "Map the retry code"}, nil)
	workerMust(t, err)
	if !blocked.IsError || !strings.HasPrefix(blocked.Text, "No scout model is available right now (nowhere/one: ") {
		t.Fatalf("blocked = %+v", blocked)
	}
	notes, _ := blocked.Details["notes"].([]string)
	if len(notes) != 2 {
		t.Fatalf("notes = %q", notes)
	}
	if models := e.llmModels(); len(models) != 0 {
		t.Fatalf("models = %q, want no request", models)
	}
	_, err = e.discover.Execute(context.Background(), endmin.DiscoverParams{Prompt: "Map again"}, nil)
	if err == nil || !strings.Contains(err.Error(), "Wait for the user") {
		t.Fatalf("second call err = %v, want the wait note", err)
	}
}
