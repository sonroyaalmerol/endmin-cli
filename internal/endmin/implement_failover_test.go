package endmin_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func implementStatusHandler(e *workerEnv) {
	e.runner.Handler = func(call Call) (endmin.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return OK(""), nil
		}
		return e.exec(call)
	}
}

func TestImplementWorkerSkipsUnrunnableModels(t *testing.T) {
	e := workerNewEnv(t)
	prepareImplementRun(e, "run-skip2")
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"nowhere/missing-model", "zai/glm-5.4"}
	e.impl = endmin.NewImplementWorker(e.deps(cfg))
	implementStatusHandler(e)

	done, err := e.impl.Execute(context.Background(), endmin.ImplementParams{Prompt: "Step 1", RunID: "run-skip2"}, nil)
	workerMust(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v", done)
	}
	notes, _ := done.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "nowhere/missing-model: ") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestImplementWorkerStopsOnUnclassifiedFailure(t *testing.T) {
	e := workerNewEnv(t)
	prepareImplementRun(e, "run-stop1")
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	e.impl = endmin.NewImplementWorker(e.deps(cfg))
	implementStatusHandler(e)
	e.set(func() { e.llmStatus = http.StatusTeapot })

	_, err := e.impl.Execute(context.Background(), endmin.ImplementParams{Prompt: "Step 1", RunID: "run-stop1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %v", err)
	}
	if models := e.llmModels(); len(models) != 1 {
		t.Fatalf("models = %v, want only the first model tried", models)
	}
}

func TestImplementWorkerFailsOverOnQuotaText(t *testing.T) {
	e := workerNewEnv(t)
	prepareImplementRun(e, "run-quota1")
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4"}
	e.impl = endmin.NewImplementWorker(e.deps(cfg))
	implementStatusHandler(e)
	e.set(func() { e.agyFailure = &endmin.Result{Code: 1, Stderr: "429 rate limit exceeded"} })

	done, err := e.impl.Execute(context.Background(), endmin.ImplementParams{Prompt: "Step 1", RunID: "run-quota1"}, nil)
	workerMust(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v", done)
	}
	notes, _ := done.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "antigravity/gemini-4-carbon-medium: rate limited") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestImplementWorkerWalkIsExhausted(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	impl := endmin.NewImplementWorker(e.deps(cfg))
	tried := 0
	var notes []string
	_, err := endmin.WalkImplementer(impl, context.Background(), llm.NewFailoverLedger(nil), &notes, func(string) error {
		tried++
		return llm.FailoverWith(llm.FailoverProvider, errors.New("boom"))
	})
	var exhausted *llm.FailoverExhaustedError
	if !errors.As(err, &exhausted) || exhausted.Slot != "implementer" || len(exhausted.Attempts) != 2 || tried != 2 {
		t.Fatalf("err = %v tried = %d notes = %q", err, tried, notes)
	}
}
