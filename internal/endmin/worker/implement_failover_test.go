package worker_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
)

func implementStatusHandler(e *env) {
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
}

func TestImplementWorkerSkipsUnrunnableModels(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-skip2")
	cfg := endmintest.TestPrefs()
	cfg.Roles[role.Implementer] = []string{"nowhere/missing-model", "zai/glm-5.4"}
	e.impl = worker.NewImplementWorker(e.deps(cfg, nil, nil))
	implementStatusHandler(e)

	done, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "Step 1", RunID: "run-skip2"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v", done)
	}
	notes, _ := done.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "nowhere/missing-model: ") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestImplementWorkerStopsOnUnclassifiedFailure(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-stop1")
	cfg := endmintest.TestPrefs()
	cfg.Roles[role.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	e.impl = worker.NewImplementWorker(e.deps(cfg, nil, nil))
	implementStatusHandler(e)
	e.set(func() { e.llmStatus = http.StatusTeapot })

	_, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "Step 1", RunID: "run-stop1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %v", err)
	}
	if models := e.llmModels(); len(models) != 1 {
		t.Fatalf("models = %v, want only the first model tried", models)
	}
}

func TestImplementWorkerFailsOverOnQuotaText(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-quota1")
	cfg := endmintest.TestPrefs()
	cfg.Roles[role.Implementer] = []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4"}
	e.impl = worker.NewImplementWorker(e.deps(cfg, nil, nil))
	implementStatusHandler(e)
	e.set(func() { e.agyFailure = &worker.Result{Code: 1, Stderr: "429 rate limit exceeded"} })

	done, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "Step 1", RunID: "run-quota1"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v", done)
	}
	notes, _ := done.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "antigravity/gemini-4-carbon-medium: rate limited") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestImplementWorkerWalkIsExhausted(t *testing.T) {
	e := newEnv(t)
	cfg := endmintest.TestPrefs()
	cfg.Roles[role.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	impl := worker.NewImplementWorker(e.deps(cfg, nil, nil))
	tried := 0
	var notes []string
	_, err := worker.WalkImplementer(impl, context.Background(), failover.NewLedger(nil), &notes, func(string) error {
		tried++
		return failover.With(failover.Provider, errors.New("boom"))
	})
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) || exhausted.Slot != "implementer" || len(exhausted.Attempts) != 2 || tried != 2 {
		t.Fatalf("err = %v tried = %d notes = %q", err, tried, notes)
	}
}
