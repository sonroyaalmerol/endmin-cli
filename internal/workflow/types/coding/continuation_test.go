package coding_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestResumingAPlanSkipsSettledSteps(t *testing.T) {
	e, id, asked := planEnv(t, threeSteps, approveEvery)
	_, err := e.execute("implement_plan", `{"from":3}`)
	must.OK(t, err)
	*asked = nil
	res, err := e.execute("implement_plan", `{}`)
	must.OK(t, err)
	if res.IsError || !strings.Contains(res.Text, coding.PlanDoneText) || e.readState(id).ImplementCalls != 3 || askedFor(*asked, "step 3 of 3") {
		t.Fatalf("resume = %q, asked %d times, want only first two pending steps", res.Text, len(*asked))
	}
}

func TestInterruptedRefinementNeedsItsOwnReview(t *testing.T) {
	reviews := 0
	phase := 1
	e, id := passTestEnv(t, func(e *env, pass int, stage string) string {
		if stage == "review" {
			reviews++
			return reviewSubmit("approve", "Inspected the declarations and fixtures in cache.txt, partial.go and more.go.")
		}
		if phase == 1 {
			if err := os.WriteFile(filepath.Join(e.project, "cache.txt"), []byte(longText(80)), 0600); err != nil {
				t.Error(err)
			}
			return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
		}
		if phase == 2 {
			if err := os.WriteFile(filepath.Join(e.project, "partial.go"), []byte("package retry\n"), 0600); err != nil {
				t.Error(err)
			}
			return testkit.LLMSubmit("## Changes\nPartial.\n\n## Checks\nMissing fixture.", "blocked")
		}
		if err := os.WriteFile(filepath.Join(e.project, "more.go"), []byte("package retry\n"), 0600); err != nil {
			t.Error(err)
		}
		return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
	})
	res, err := e.execute("implement_worker", `{"prompt":"implement"}`)
	must.OK(t, err)
	if res.IsError {
		t.Fatal(res.Text)
	}
	phase = 2
	res, err = e.execute("refine_worker", `{"focus":"add fixture"}`)
	must.OK(t, err)
	state := e.readState(id)
	if !res.IsError || !slices.Contains(state.PassReviewFiles, "partial.go") || !strings.Contains(state.PassReviewMissed, "add fixture") || state.PassReviewPending == "" {
		t.Fatalf("refinement = %s, pending files %v, missing %q", res.Text, state.PassReviewFiles, state.PassReviewMissed)
	}
	phase = 3
	res, err = e.execute("implement_worker", `{"prompt":"continue"}`)
	must.OK(t, err)
	if res.IsError || reviews != 3 || e.readState(id).PassReviewPending != "" {
		t.Fatalf("result = %s, reviews %d", res.Text, reviews)
	}
}
