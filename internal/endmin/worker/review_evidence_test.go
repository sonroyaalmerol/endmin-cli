package worker_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func TestAppendReviewEvidenceGolden(t *testing.T) {
	task := "Review the retry change"
	evidence := "Impacted declarations:\n- internal/retry/retry.go:12 retry.Retry\nCheck delta: new=1"
	got := worker.AppendReviewEvidence(task, evidence)
	want := "Review the retry change\n\n## Evidence\nImpacted declarations:\n- internal/retry/retry.go:12 retry.Retry\nCheck delta: new=1"
	if got != want {
		t.Fatalf("prompt = %q\nwant %q", got, want)
	}
	if got := worker.AppendReviewEvidence(task, "  \n "); got != task {
		t.Fatalf("an empty evidence block must not change the prompt: %q", got)
	}
	long := strings.Repeat("x", worker.ReviewEvidenceCap+10)
	capped := worker.AppendReviewEvidence(task, long)
	if len(capped) > len(task)+len(worker.ReviewEvidenceFmt)+worker.ReviewEvidenceCap+len("\n[truncated]") {
		t.Fatalf("capped prompt is %d bytes", len(capped))
	}
	if !strings.Contains(capped, "\n[truncated]") {
		t.Fatalf("capped prompt must mark the truncation")
	}
}

func TestReviewPromptCarriesEvidence(t *testing.T) {
	e := newEnv(t)
	e.stagedRun(true)
	params := worker.DiscoverParams{
		Prompt:      reviewTask,
		Stage:       "review",
		RunID:       runID,
		ReviewPaths: []string{"retry.go"},
		Evidence:    "Impacted declarations:\n- retry.go:1 retry.Retry",
	}
	if _, err := e.discover.Execute(context.Background(), params, nil); err != nil {
		t.Fatal(err)
	}
	prompt := ""
	for _, call := range e.runner.Calls() {
		if call.Name != "agy" || len(call.Args) == 0 {
			continue
		}
		last := call.Args[len(call.Args)-1]
		if strings.Contains(last, "## Evidence") {
			prompt = last
		}
	}
	if prompt == "" {
		prompt = e.llmPrompt
	}
	if !strings.Contains(prompt, "## Evidence\nImpacted declarations:\n- retry.go:1 retry.Retry") {
		t.Fatalf("review prompt lacks the evidence block: %q", prompt)
	}
}
