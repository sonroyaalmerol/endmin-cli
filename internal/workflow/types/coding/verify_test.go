package coding

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const doneHandoff = "## Changes\nAdded a cache.\n\n## Checks\ngo test ./... passed.\n\n## Deviations\nNone.\n\n## Remaining risks\nNone."

type verifyCall struct {
	prompt string
	in     VerifyInput
}

// verifying is a run in Execute that changed a tracked file and created one,
// whose verifier answers with the outcomes given, one per call.
func verifying(t *testing.T, outcomes ...spec.Outcome) (*Engine, spec.Marker, *[]verifyCall) {
	t.Helper()
	e, marker, write := inRepository(t)
	write("README", "x\ny\n")
	write("cache/cache.go", "package cache\n\nfunc Get() int { return 1 }\n")
	e.cfg.Setting = func(key string) string {
		if key == CommitSetting {
			return "false"
		}
		return ""
	}
	e.host.AppendEntry(workflow.WorkerReceiptType, map[string]any{"runId": marker.ID, "stage": "implement", "artifact": "report.md", "model": "m"})
	calls := &[]verifyCall{}
	e.verify = func(_ context.Context, _, prompt string, in VerifyInput, _ adapter.Update) (spec.Outcome, string, error) {
		*calls = append(*calls, verifyCall{prompt: prompt, in: in})
		if len(*calls) > len(outcomes) {
			t.Fatalf("verified %d times, want at most %d", len(*calls), len(outcomes))
		}
		return outcomes[len(*calls)-1], "## Findings\ncache/cache.go:3: Get ignores the key the task asks for.", nil
	}
	return e, marker, calls
}

func handOff(t *testing.T, e *Engine, markdown string) adapter.ToolResult {
	t.Helper()
	raw, err := json.Marshal(handoffParams{Markdown: markdown, Outcome: string(workflow.OutcomeDone)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.workflowHandoff(t.Context(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func savedHandoff(t *testing.T, e *Engine, marker spec.Marker) string {
	t.Helper()
	data, err := e.store.ReadFile(e.store.ArtifactPath(marker.ID, workflow.StageExecute))
	if err != nil {
		return ""
	}
	return string(data)
}

func TestVerificationSendsAChangeWithWorkLeftBackToExecute(t *testing.T) {
	e, marker, calls := verifying(t, spec.OutcomeChanges)
	res := handOff(t, e, doneHandoff)
	if !res.IsError || !strings.Contains(res.Text, "return 1 of 3") || !strings.Contains(res.Text, "Get ignores the key") {
		t.Fatalf("a change with work left should come back with the findings, got %+v", res)
	}
	if saved := savedHandoff(t, e, marker); saved != "" {
		t.Fatalf("a refused handoff was saved: %q", saved)
	}
	in := (*calls)[0].in
	if !strings.Contains(in.Diff, "+y") || !strings.Contains(in.Diff, "+++ b/cache/cache.go") {
		t.Fatalf("the reviewer should see the edit and the new untracked file, got diff:\n%s", in.Diff)
	}
	if in.Handoff != doneHandoff || !strings.Contains((*calls)[0].prompt, "add a cache") {
		t.Fatalf("the reviewer should get the handoff and the task, got %+v", (*calls)[0])
	}
}

func TestVerificationRecordsWhatIsStillOpenAfterTheLastReturn(t *testing.T) {
	e, marker, _ := verifying(t, spec.OutcomeChanges, spec.OutcomeChanges, spec.OutcomeChanges, spec.OutcomeChanges)
	for round := 1; round <= MaxVerifyReturns; round++ {
		if res := handOff(t, e, doneHandoff); !res.IsError {
			t.Fatalf("return %d should refuse the handoff, got %+v", round, res)
		}
	}
	if res := handOff(t, e, doneHandoff); res.IsError {
		t.Fatalf("after %d returns the handoff should be saved, got %q", MaxVerifyReturns, res.Text)
	}
	saved := savedHandoff(t, e, marker)
	if !strings.Contains(saved, "## Verification\n") || !strings.Contains(saved, "### Findings\n") || strings.Contains(saved, "\n## Findings") {
		t.Fatalf("the open findings should be recorded in the handoff, got:\n%s", saved)
	}
}

func TestAVerifiedChangeIsSavedAsWritten(t *testing.T) {
	e, marker, calls := verifying(t, spec.OutcomeApprove)
	if res := handOff(t, e, doneHandoff); res.IsError {
		t.Fatalf("a verified change should be saved, got %q", res.Text)
	}
	if saved := strings.TrimSpace(savedHandoff(t, e, marker)); saved != doneHandoff {
		t.Fatalf("a verified handoff should be saved unchanged, got:\n%s", saved)
	}
	if len(*calls) != 1 {
		t.Fatalf("verified %d times, want once", len(*calls))
	}
}

func TestVerificationTurnedOffLeavesTheHandoffAlone(t *testing.T) {
	e, marker, calls := verifying(t)
	e.cfg.Setting = func(key string) string { return "false" }
	if res := handOff(t, e, doneHandoff); res.IsError {
		t.Fatalf("with verification off the handoff should be saved, got %q", res.Text)
	}
	if len(*calls) != 0 || savedHandoff(t, e, marker) == "" {
		t.Fatalf("with verification off nothing should be verified, got %d calls", len(*calls))
	}
}

func TestAReviewerThatCannotRunLeavesTheChangeMarkedNotVerified(t *testing.T) {
	e, marker, _ := verifying(t)
	e.verify = func(context.Context, string, string, VerifyInput, adapter.Update) (spec.Outcome, string, error) {
		return "", "", errors.New("no Reviewer model is ready")
	}
	if res := handOff(t, e, doneHandoff); res.IsError {
		t.Fatalf("a reviewer that cannot run should not stop the run, got %q", res.Text)
	}
	if saved := savedHandoff(t, e, marker); !strings.Contains(saved, "Not verified: no Reviewer model is ready") {
		t.Fatalf("the handoff should say it was not verified, got:\n%s", saved)
	}
}

func TestTheLinesOfANewFileCanBeCited(t *testing.T) {
	cited := DiffCitations(newFileDiff("cache/cache.go", []byte("package cache\n\nfunc Get() int { return 1 }\n")))
	if !cited["cache/cache.go:1"] || !cited["cache/cache.go:3"] || cited["cache/cache.go:4"] {
		t.Fatalf("lines 1 to 3 of the new file should be citable and no more, got %v", cited)
	}
}
