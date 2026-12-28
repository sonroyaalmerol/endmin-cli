package discovery

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const patch = "diff --git a/orders.go b/orders.go\n--- a/orders.go\n+++ b/orders.go\n@@ -1 +1 @@\n-old\n+new\n@@ -40 +40 @@\n-legacy\n+fixed\n"

func TestReviewNeedsDeliveredChanges(t *testing.T) {
	approved := spec.StageOutput{Stage: spec.StageReview, Outcome: spec.OutcomeApprove, Markdown: "## Verdict\napprove\n\n## Findings\nVerified the discount in orders.go."}
	files := map[string]string{"/run/report.md": "I read orders.go", "/run/diff": patch}
	evidence := map[string]bool{}
	r := newReview(ScoutParams{Diff: patch, ReviewFiles: files}, evidence)
	tools := ScoutTools(t.TempDir(), map[string]bool{}, nil, ScoutInputs{Files: files, review: r})
	call := func(name, args string) string {
		t.Helper()
		page, err := scoutTool(t, tools, name).Run(t.Context(), json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		r.delivered(llm.ToolCall{Name: name, Arguments: args}, page)
		return page
	}
	call(ReadArtifact, `{"path":"/run/report.md"}`)
	if err := r.check(approved); err == nil {
		t.Fatal("approved on the handoff alone")
	}
	if _, err := scoutTool(t, tools, ReadArtifact).Run(t.Context(), json.RawMessage(`{"path":"/run/other.md"}`)); err == nil {
		t.Fatal("read unauthorized file")
	}
	if text := call(ReviewDiff, `{"path":"orders.go","hunk":2}`); !strings.Contains(text, "+fixed") || strings.Contains(text, "+new") {
		t.Fatal(text)
	}
	if !evidence["orders.go:40"] || evidence["orders.go:1"] {
		t.Fatal(evidence)
	}
	if err := r.check(approved); err == nil {
		t.Fatal("approved without first hunk")
	}
	if text := call(ReviewRemaining, `{}`); !strings.Contains(text, "orders.go") {
		t.Fatal(text)
	}
	call("read_file", `{"path":"/run/diff","limit":6}`)
	if err := r.check(approved); err != nil {
		t.Fatal(err)
	}
	approved.Markdown = "## Verdict\napprove\n\n## Findings\nNone."
	if err := r.check(approved); err == nil {
		t.Fatal("accepted without a reference to the inspected code")
	}
}

func TestLargeReviewUsesPriorApprovalsAndInspectsRemainingChanges(t *testing.T) {
	diff := "diff --git a/old.go b/old.go\n" + strings.Repeat("+existing change\n", 100000) + patch
	r := newReview(ScoutParams{Diff: diff, Approved: map[string]bool{"old.go": true}}, map[string]bool{})
	if text := r.summary(true); strings.Contains(text, "old.go") || !strings.Contains(text, "orders.go") {
		t.Fatal(text)
	}
	page, err := r.read(reviewArgs{})
	if err != nil || !strings.Contains(page, "+fixed") || strings.Contains(page, "existing change") {
		t.Fatal(page, err)
	}
	output := spec.StageOutput{Stage: spec.StageReview, Outcome: spec.OutcomeApprove, Markdown: "Checked orders.go against old.go."}
	if err := r.check(output); err == nil {
		t.Fatal("credited an undelivered page")
	}
	r.delivered(llm.ToolCall{Name: ReviewDiff}, page)
	if err := r.check(output); err != nil {
		t.Fatal(err)
	}
}

func TestAReviewPageFitsWhatAnAgyModelIsShown(t *testing.T) {
	diff := patch + strings.Repeat("+another line of the change\n", 5000)
	for provider, limit := range map[string]int{"antigravity": 10 << 10, "zai": 32 << 10} {
		r := newReview(ScoutParams{Diff: diff, Model: spec.ModelRef{Provider: provider, ID: "m"}}, map[string]bool{})
		page, err := r.read(reviewArgs{})
		if err != nil || len(page) > limit || len(page) < limit/2 {
			t.Fatalf("%s got a page of %d bytes, %v; want it to fill most of %d", provider, len(page), err, limit)
		}
	}
}

func TestFinalReviewNeedsCodeEvenWithPriorApprovals(t *testing.T) {
	r := newReview(ScoutParams{Diff: patch, Approved: map[string]bool{"orders.go": true}}, map[string]bool{})
	output := spec.StageOutput{Stage: spec.StageReview, Outcome: spec.OutcomeApprove, Markdown: "Verified orders.go."}
	if err := r.check(output); err == nil {
		t.Fatal("final review reused all pass approvals without inspecting code")
	}
	output.Outcome = spec.OutcomeChanges
	if err := r.check(output); err != nil {
		t.Fatal(err)
	}
}
