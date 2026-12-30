package coding

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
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
	raw, err := json.Marshal(map[string]string{"markdown": markdown, "outcome": string(workflow.OutcomeDone)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Execute(t.Context(), ToolWorkflowHandoff, "", raw, nil)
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
	if !res.IsError || !strings.Contains(res.Text, "found work left") || !strings.Contains(res.Text, "Get ignores the key") {
		t.Fatalf("a change with work left should come back with the findings, got %+v", res)
	}
	if saved := savedHandoff(t, e, marker); saved != "" {
		t.Fatalf("a refused handoff was saved: %q", saved)
	}
	if !strings.Contains((*calls)[0].prompt, "before/after samples") {
		t.Fatal("the verifier did not receive the performance evidence rule")
	}
	in := (*calls)[0].in
	if !strings.Contains(in.Diff, "+y") || !strings.Contains(in.Diff, "+++ b/cache/cache.go") {
		t.Fatalf("the reviewer should see the edit and the new untracked file, got diff:\n%s", in.Diff)
	}
	if in.Handoff != doneHandoff || !strings.Contains((*calls)[0].prompt, "add a cache") {
		t.Fatalf("the reviewer should get the handoff and the task, got %+v", (*calls)[0])
	}
}

func TestVerificationRecordsWhatIsStillOpenAfterRepeatedFindings(t *testing.T) {
	e, marker, _ := verifying(t, spec.OutcomeChanges, spec.OutcomeChanges)
	if res := handOff(t, e, doneHandoff); !res.IsError {
		t.Fatalf("the first return should refuse the handoff, got %+v", res)
	}
	if res := handOff(t, e, doneHandoff); res.IsError {
		t.Fatalf("repeated findings on the same tree should be saved, got %q", res.Text)
	}
	saved := savedHandoff(t, e, marker)
	if !strings.Contains(saved, "## Verification\n") || !strings.Contains(saved, "### Findings\n") || strings.Contains(saved, "\n## Findings") {
		t.Fatalf("the open findings should be recorded in the handoff, got:\n%s", saved)
	}
}

func TestVerificationRecordsARepeatedReportOverANewTree(t *testing.T) {
	e, marker, _ := verifying(t, spec.OutcomeChanges, spec.OutcomeChanges)
	if res := handOff(t, e, doneHandoff); !res.IsError {
		t.Fatalf("the first return should refuse the handoff, got %+v", res)
	}
	writeFile(t, e.host.Cwd(), "README", "x\nz\n")
	if res := handOff(t, e, doneHandoff); res.IsError {
		t.Fatalf("repeated findings on a new tree should be saved, got %q", res.Text)
	}
	if saved := savedHandoff(t, e, marker); !strings.Contains(saved, "same findings or tree repeated") {
		t.Fatalf("the handoff should record the repeated findings, got:\n%s", saved)
	}
}

func TestVerificationRecordsANewReportOnTheSameTree(t *testing.T) {
	e, marker, _ := verifying(t)
	reports := []string{"## Findings\ncache/cache.go:3: first finding.", "## Findings\ncache/cache.go:3: second finding."}
	next := 0
	e.verify = func(context.Context, string, string, VerifyInput, adapter.Update) (spec.Outcome, string, error) {
		report := reports[next]
		next++
		return spec.OutcomeChanges, report, nil
	}
	if res := handOff(t, e, doneHandoff); !res.IsError {
		t.Fatalf("the first return should refuse the handoff, got %+v", res)
	}
	if res := handOff(t, e, doneHandoff); res.IsError {
		t.Fatalf("new findings on the same tree should be saved, got %q", res.Text)
	}
	if saved := savedHandoff(t, e, marker); !strings.Contains(saved, "same findings or tree repeated") {
		t.Fatalf("the handoff should record the repeated tree, got:\n%s", saved)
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

func TestTheReviewerJudgesWhereThePrinciplesMayBeBroken(t *testing.T) {
	e, marker, calls := verifying(t, spec.OutcomeApprove)
	e.impl.Rules().Begin(t.Context(), marker.ID, e.host.Cwd())
	writeFile(t, e.host.Cwd(), "cache/load.go", "package cache\n\nfunc load() {\n\tdefer func() { recover() }()\n}\n")
	e.host.AppendEntry(workflow.WorkerReceiptType, map[string]any{"runId": marker.ID, "stage": "implement", "artifact": "report.md", "model": "m"})
	handOff(t, e, doneHandoff)
	prompt := (*calls)[0].prompt
	if !strings.Contains(prompt, "cache/load.go:4 principle fix-root-causes") || !strings.Contains(prompt, "# Fix Root Causes") {
		t.Fatalf("the reviewer was not given the candidate and its principle:\n%s", prompt)
	}
	if strings.Contains(prompt, "# Attack the Premise") {
		t.Fatalf("the reviewer got a principle no candidate names:\n%s", prompt)
	}
}

func TestTheReviewerJudgesTheCodeAChangeLeftUnused(t *testing.T) {
	e, _, calls := verifying(t, spec.OutcomeApprove)
	writeFile(t, e.host.Cwd(), "cache/load.go", "package cache\n\nfunc leftBehind() {}\n")
	if res := handOff(t, e, doneHandoff); res.IsError {
		t.Fatalf("hand off: %+v", res)
	}
	if prompt := (*calls)[0].prompt; !strings.Contains(prompt, "cache/load.go:3-3 func leftBehind") {
		t.Fatalf("the reviewer was not given the unused function:\n%s", prompt)
	}
}

func TestTheSecondReturnAsksToTestThePremise(t *testing.T) {
	e, _, _ := verifying(t, spec.OutcomeChanges, spec.OutcomeChanges)
	reports := []string{"## Findings\ncache/cache.go:3: first finding.", "## Findings\ncache/cache.go:3: second finding."}
	next := 0
	e.verify = func(context.Context, string, string, VerifyInput, adapter.Update) (spec.Outcome, string, error) {
		report := reports[next]
		next++
		return spec.OutcomeChanges, report, nil
	}
	if res := handOff(t, e, doneHandoff); strings.Contains(res.Text, "Attack the Premise") {
		t.Fatalf("the first return already questions the premise: %s", res.Text)
	}
	writeFile(t, e.host.Cwd(), "README", "x\nz\n")
	if res := handOff(t, e, doneHandoff); !strings.Contains(res.Text, "# Attack the Premise") {
		t.Fatalf("the second return should ask to test the premise: %s", res.Text)
	}
}

func writeFile(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFinalReviewRejectsEditDuringInspection(t *testing.T) {
	e, marker, _ := verifying(t)
	e.verify = func(context.Context, string, string, VerifyInput, adapter.Update) (spec.Outcome, string, error) {
		writeFile(t, e.host.Cwd(), "README", "edited during review\n")
		return spec.OutcomeApprove, "Checked README.", nil
	}
	if result := handOff(t, e, doneHandoff); !result.IsError || !strings.Contains(result.Text, "during review") {
		t.Fatal(result)
	}
	if saved := savedHandoff(t, e, marker); saved != "" {
		t.Fatal(saved)
	}
}

func TestAnUnverifiedChangeIsCommittedOnlyWhenTheUserAgrees(t *testing.T) {
	const handoff = doneHandoff + "\n\n## Commits\n- feat(cache): add a cache | README, cache/cache.go"
	for name, tc := range map[string]struct {
		outcomes  []spec.Outcome
		answer    string
		asked     bool
		committed bool
	}{
		"verified":        {outcomes: []spec.Outcome{spec.OutcomeApprove}, committed: true},
		"agreed":          {outcomes: []spec.Outcome{spec.OutcomeBlocked}, answer: commitUnverifiedYes, asked: true, committed: true},
		"refused":         {outcomes: []spec.Outcome{spec.OutcomeBlocked}, answer: commitUnverifiedNo, asked: true},
		"nobody answered": {outcomes: []spec.Outcome{spec.OutcomeBlocked}, asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, marker, _ := verifying(t, tc.outcomes...)
			e.cfg.Setting = nil
			ports := e.host.(*testkit.FakePorts)
			asked := false
			ports.SelectFn = func(ctx context.Context, title string, _ []string) (string, bool) {
				asked = true
				if !strings.Contains(title, "gave no verdict") || risk.Of(ctx) != risk.High {
					t.Errorf("asked %q at risk %v", title, risk.Of(ctx))
				}
				return tc.answer, tc.answer != ""
			}
			if res := handOff(t, e, handoff); res.IsError {
				t.Fatal(res.Text)
			}
			if err := e.RunCommand(t.Context(), CmdWorkflowNext, "--auto"); err != nil {
				t.Fatal(err)
			}
			status := uncommitted(t, e.host.Cwd())
			if committed := !strings.Contains(status, "cache"); asked != tc.asked || committed != tc.committed {
				t.Fatalf("asked %v, committed %v, want %v, %v; status:\n%s", asked, committed, tc.asked, tc.committed, status)
			}
			if st, err := e.store.ReadState(marker.ID); err != nil || !st.Completed {
				t.Fatalf("the run should complete either way: %+v, %v", st, err)
			}
		})
	}
}

func TestEveryRefusedHandoffIsReported(t *testing.T) {
	e, _, _ := verifying(t, spec.OutcomeChanges)
	var got []string
	e.cfg.Events = func(_ string, data any) {
		if rejected, ok := data.(OutputRejectedData); ok {
			got = append(got, rejected.Violations...)
		}
	}
	if res := handOff(t, e, doneHandoff); !res.IsError {
		t.Fatalf("handoff = %q, want it sent back", res.Text)
	}
	if len(got) != 1 || strings.Contains(got[0], "\n") {
		t.Fatalf("reported = %q, want the refusal once, on one line", got)
	}
}
