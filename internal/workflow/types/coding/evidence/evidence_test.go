package evidence

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"
)

func TestAPassingCheckListsNoStackFrames(t *testing.T) {
	frames := []checks.Frame{{File: "a_test.go", Line: 12}, {File: "b_test.go", Line: 40}}
	report := checks.Report{Results: []checks.Result{
		{Name: "go-test", Passed: true, Frames: frames},
		{Name: "go-vet", Passed: false, Frames: frames[:1]},
	}}
	summary := evidenceSummary(evidenceRecord{ID: "ev-1", Kind: "check"}, report, nil)
	if got := strings.Count(summary, "- frame "); got != 1 {
		t.Fatalf("summary lists %d frames, want only the failing check's one:\n%s", got, summary)
	}
}

func TestAppendReviewEvidenceGolden(t *testing.T) {
	task := "Review the retry change"
	text := "Impacted declarations:\n- internal/retry/retry.go:12 retry.Retry\nCheck delta: new=1"
	got := AppendReviewEvidence(task, text)
	want := "Review the retry change\n\n## Evidence\nImpacted declarations:\n- internal/retry/retry.go:12 retry.Retry\nCheck delta: new=1"
	if got != want {
		t.Fatalf("prompt = %q\nwant %q", got, want)
	}
	if got := AppendReviewEvidence(task, "  \n "); got != task {
		t.Fatalf("an empty evidence block must not change the prompt: %q", got)
	}
	long := strings.Repeat("x", 64<<10)
	if whole := AppendReviewEvidence(task, long); !strings.HasSuffix(whole, long) {
		t.Fatalf("long evidence must reach the prompt whole, got %d bytes", len(whole))
	}
}

func TestAFailureNoParserReadShowsItsOutput(t *testing.T) {
	report := checks.Report{Results: []checks.Result{
		{Name: "go-build", Stderr: "go: go.mod file not found in current directory or any parent directory\n"},
		{Name: "go-vet", Diags: []checks.Diag{{File: "a.go", Line: 3, Msg: "unreachable code"}}, Stderr: "noise"},
		{Name: "go-test", Passed: true, Stdout: "ok"},
	}}
	summary := evidenceSummary(evidenceRecord{ID: "ev-1", Kind: evidenceKindBaseline, Head: "abc"}, report, nil)
	if !strings.Contains(summary, "- output go-build\ngo: go.mod file not found") {
		t.Fatalf("the unparsed build failure is missing:\n%s", summary)
	}
	if strings.Contains(summary, "noise") || strings.Contains(summary, "- output go-test") {
		t.Fatalf("only failures nothing else explains show output:\n%s", summary)
	}
	if !strings.Contains(summary, BaselineHeadNote) {
		t.Fatalf("a baseline must say it ran without uncommitted files:\n%s", summary)
	}
}

func TestFailureOutputPrefersStderrThenStdoutThenTheError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result checks.Result
		want   string
	}{
		{"stderr", checks.Result{Stderr: " go: no module \n", Stdout: "other"}, "go: no module"},
		{"stdout", checks.Result{Stdout: "printed\n"}, "printed"},
		{"timeout", checks.Result{TimedOut: true, Error: "signal: killed"}, "timed out"},
		{"error", checks.Result{Error: "exec: not found"}, "exec: not found"},
	} {
		if got := failureOutput(tc.result); got != tc.want {
			t.Fatalf("%s: failureOutput = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFailedTestsAreTheFailuresOfTheNewestCheckRecord(t *testing.T) {
	store := workflow.New(t.TempDir(), fstest.MapFS{})
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	r := New(Config{Store: store})
	record := evidenceRecord{ID: "ev-1", Kind: evidenceKindCheck, Report: &checks.Report{Results: []checks.Result{{Tests: []checks.TestResult{
		{Pkg: "m/a", Name: "TestGood", Action: "pass"},
		{Pkg: "m/a", Name: "TestBad", Action: "fail"},
	}}}}}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFile(filepath.Join(r.evidenceDir("run-1"), "001-check.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	want := []projectcheck.TestID{{Package: "m/a", Name: "TestBad"}}
	if got := r.FailedTests("run-1"); !slices.Equal(got, want) {
		t.Errorf("FailedTests = %v, want %v, the only test that failed", got, want)
	}
}

func TestReviewEvidenceLeadsWithAFailedRestorationPastTheCap(t *testing.T) {
	store := workflow.New(t.TempDir(), fstest.MapFS{})
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	cwd := t.TempDir()
	testkit.GitInitEmpty(t, cwd)
	file := filepath.Join(cwd, "sample")
	testkit.Must(t, os.WriteFile(file, []byte("before"), 0600))
	testkit.GitCommitAll(t, cwd, "before")
	r := New(Config{
		Store:       store,
		StageName:   func(int) string { return "execute" },
		RunCwd:      func(string) (string, error) { return cwd, nil },
		PendingDiff: func(context.Context, string) (string, error) { return "", nil },
	})
	dirty := toolloop.MutationResult{Path: "dirty.go", Restoration: toolloop.RestorationFailed}
	if err := r.RecordMutation(t.Context(), "run-1", dirty); err != nil {
		t.Fatal(err)
	}
	for i := range reviewMutationCap + 2 {
		proof := toolloop.MutationResult{Path: fmt.Sprintf("clean%d.go", i), Restoration: toolloop.RestorationDone}
		if err := r.RecordMutation(t.Context(), "run-1", proof); err != nil {
			t.Fatal(err)
		}
	}
	tree, _ := r.treeState(t.Context(), cwd)
	_, err := r.writeEvidence(spec.Marker{ID: "run-1"}, evidenceRecord{Kind: evidenceKindCheck, Tree: tree, Delta: &checks.Delta{}}, "check")
	testkit.Must(t, err)
	got := r.ReviewEvidenceFor(t.Context(), "run-1")
	if !strings.Contains(got, "Check delta:") {
		t.Fatal("current delta missing")
	}
	if !strings.HasPrefix(got, "DIRTY WORKTREE: break_check did not restore dirty.go") {
		t.Errorf("review evidence = %q, want the failed restoration first however many proofs follow", got)
	}
	if !strings.Contains(got, "- and 2 earlier") || strings.Contains(got, "clean1.go") || !strings.Contains(got, "clean2.go") {
		t.Errorf("review evidence = %q, want only the newest %d proofs and a count of the rest", got, reviewMutationCap)
	}
	testkit.Must(t, os.WriteFile(file, []byte("after"), 0600))
	if got := r.ReviewEvidenceFor(t.Context(), "run-1"); strings.Contains(got, "clean2.go") || strings.Contains(got, "Check delta:") || !strings.Contains(got, "DIRTY WORKTREE") {
		t.Fatalf("review after edit = %q", got)
	}
}

func TestLatestChecksReadsTheNewestCheckRecordOfTheRun(t *testing.T) {
	store := workflow.New(t.TempDir(), fstest.MapFS{})
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	r := New(Config{Store: store})
	const run = "run-1"
	dir := r.evidenceDir(run)
	older := evidenceRecord{ID: "ev-1", Kind: evidenceKindCheck, Run: run, Report: &checks.Report{Results: []checks.Result{{Name: "go-vet", Argv: []string{"go", "vet"}, Passed: true}}}}
	newer := evidenceRecord{ID: "ev-2", Kind: evidenceKindCheck, Run: run, Report: &checks.Report{Results: []checks.Result{
		{Name: "go-test", Argv: []string{"go", "test", "./..."}, Passed: false, Stderr: "FAIL core\n"},
		{Name: "go-build", Passed: false, Error: "context canceled"},
	}}}
	for _, rec := range []evidenceRecord{older, newer} {
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d-%s.json", evidenceSeqOf(rec.ID), rec.Kind)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := r.LatestChecks(run)
	want := []adapter.Check{
		{Command: "go test ./...", Passed: false, Evidence: "FAIL core"},
		{Command: "go-build", Passed: false, Evidence: "context canceled"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LatestChecks = %+v, want %+v: the newer record, a failed check's output, and the name of a check with no argv", got, want)
	}
}

func TestCheckCommandNamesACancelledCheckWithNoArgv(t *testing.T) {
	if got := checkCommand(checks.Result{Name: "go-test", Error: "context canceled"}); got != "go-test" {
		t.Fatalf("checkCommand = %q, want the check name go-test for a check that never started", got)
	}
	if got := checkCommand(checks.Result{Name: "go-test", Argv: []string{"go", "test", "./..."}}); got != "go test ./..." {
		t.Fatalf("checkCommand = %q, want the argv joined", got)
	}
}

func TestNeverCacheIncompleteBaseline(t *testing.T) {
	r := New(Config{})
	for _, result := range []checks.Result{{Error: "context canceled"}, {TimedOut: true}, {Code: -1}} {
		r.rememberBaseline("dir", "head", "key", checks.Report{Results: []checks.Result{result}})
		if len(r.baselines) != 0 {
			t.Fatalf("cached %+v", result)
		}
	}
	r.rememberBaseline("dir", "head", "key", checks.Report{Results: []checks.Result{{Code: 1}}})
	if len(r.baselines) != 1 {
		t.Fatal("lost a genuine failure")
	}
}

func TestWorkingChecksPreserveFailuresWithoutAssumingFreshness(t *testing.T) {
	recorder := New(Config{RunCwd: func(string) (string, error) { return t.TempDir(), nil }})
	record := evidenceRecord{ID: "ev-2", Run: "run-a", Kind: evidenceKindCheck, Scope: scopeImpacted, Report: &checks.Report{Results: []checks.Result{
		{Name: "build", Passed: true},
		{Name: "unit", Tests: []checks.TestResult{{Pkg: "a", Name: "TestA", Action: projectcheck.ActionFail}}},
		{Name: "lint", TimedOut: true},
	}}}
	show := func() string {
		t.Helper()
		data, err := json.Marshal(record)
		testkit.Must(t, err)
		return strings.Join(recorder.WorkingChecks(t.Context(), "run-a", data), "\n")
	}
	got := show()
	for _, want := range []string{"UNKNOWN workspace", "PENDING full verification", "FAIL unit", "a TestA", "INCOMPLETE lint", "PASS build"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
	record.Timed = true
	if got := show(); !strings.Contains(got, "INCOMPLETE ev-2") || strings.Contains(got, "PASS") {
		t.Fatalf("pruned record: %s", got)
	}
	record.Run = "run-b"
	if got := show(); !strings.Contains(got, "UNKNOWN check record") {
		t.Fatalf("foreign record: %s", got)
	}
}
