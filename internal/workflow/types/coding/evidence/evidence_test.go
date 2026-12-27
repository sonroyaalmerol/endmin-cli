package evidence

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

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
