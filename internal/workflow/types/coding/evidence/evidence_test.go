package evidence

import (
	"strings"
	"testing"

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
