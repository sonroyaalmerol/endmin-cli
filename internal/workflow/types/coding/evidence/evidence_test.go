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
	long := strings.Repeat("x", ReviewEvidenceCap+10)
	capped := AppendReviewEvidence(task, long)
	if len(capped) > len(task)+len(ReviewEvidenceFmt)+ReviewEvidenceCap+len("\n[truncated]") {
		t.Fatalf("capped prompt is %d bytes", len(capped))
	}
	if !strings.Contains(capped, "\n[truncated]") {
		t.Fatalf("capped prompt must mark the truncation")
	}
}
