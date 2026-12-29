package coding

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func TestMarkdownVerdict(t *testing.T) {
	cases := []struct {
		text string
		want spec.Outcome
	}{
		{"## Verdict\napprove\n\n## Findings\nnone", spec.OutcomeApprove},
		{"I checked the diff.\n\n## Verdict\n\n**changes**\n\n## Findings\na.go:1", spec.OutcomeChanges},
		{"**Verdict:** Blocked.", spec.OutcomeBlocked},
		{"# VERDICT: changes requested", spec.OutcomeChanges},
		{"## Verdict\nlooks fine to me", ""},
		{"The verdict is approve.", ""},
		{"## Findings\nnone", ""},
	}
	for _, c := range cases {
		got, ok := markdownVerdict(c.text)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("markdownVerdict(%q) = %q, %v; want %q", c.text, got, ok, c.want)
		}
	}
}

func passReviewed(t *testing.T, e *Engine, run string, files ...string) {
	t.Helper()
	if err := e.reviewPass(t.Context(), run, "Implement the step", files, &adapter.ToolResult{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAPassReviewShowsOnlyWhatChangedSinceTheApprovedOne(t *testing.T) {
	e, marker, calls := verifying(t, spec.OutcomeApprove, spec.OutcomeApprove, spec.OutcomeApprove)
	passReviewed(t, e, marker.ID, "README")
	writeFile(t, e.host.Cwd(), "README", "x\ny\nz\n")
	passReviewed(t, e, marker.ID, "README")
	first, second := (*calls)[0].in.Diff, (*calls)[1].in.Diff
	if !strings.Contains(first, "\n+y\n") {
		t.Fatalf("first pass diff = %q, want the whole change since the run began", first)
	}
	if !strings.Contains(second, "\n+z\n") || strings.Contains(second, "\n+y\n") {
		t.Fatalf("second pass diff = %q, want only the line added since the approved review", second)
	}
	handOff(t, e, doneHandoff)
	if final := (*calls)[2].in.Diff; !strings.Contains(final, "\n+y\n+z\n") {
		t.Fatalf("final review diff = %q, want the whole change of the run", final)
	}
}

func TestAReviewThatAsksForChangesKeepsTheEarlierBaseline(t *testing.T) {
	e, marker, calls := verifying(t, spec.OutcomeChanges, spec.OutcomeApprove)
	passReviewed(t, e, marker.ID, "README")
	writeFile(t, e.host.Cwd(), "README", "x\ny\nz\n")
	passReviewed(t, e, marker.ID, "README")
	if second := (*calls)[1].in.Diff; !strings.Contains(second, "\n+y\n+z\n") {
		t.Fatalf("second pass diff = %q, want the unapproved lines still shown", second)
	}
}

func TestAPassReviewIsToldOfCallersOutsideItsDiff(t *testing.T) {
	e, marker, calls := verifying(t, spec.OutcomeApprove)
	writeFile(t, e.host.Cwd(), "cache/use.go", "package cache\n\nfunc Use() int { return Get() }\n")
	passReviewed(t, e, marker.ID, "cache/cache.go")
	prompt := (*calls)[0].prompt
	if !strings.Contains(prompt, "Callers outside the diff") || !strings.Contains(prompt, "cache/use.go:3") {
		t.Fatalf("reviewer prompt = %q, want the caller of the changed function", prompt)
	}
}

func callersTold(t *testing.T, count int) string {
	t.Helper()
	e, marker, calls := verifying(t, spec.OutcomeApprove)
	source := "package cache\n"
	for i := range count {
		source += fmt.Sprintf("\nfunc Use%d() int { return Get() }\n", i)
	}
	writeFile(t, e.host.Cwd(), "cache/use.go", source)
	passReviewed(t, e, marker.ID, "cache/cache.go")
	return (*calls)[0].prompt
}

func TestAsManyCallersAsTheLimitAreAllNamed(t *testing.T) {
	prompt := callersTold(t, passReviewCallerLimit)
	if got := strings.Count(prompt, "cache/use.go:"); got != passReviewCallerLimit || strings.Contains(prompt, "more") {
		t.Fatalf("named %d callers, want all %d and no notice of more: %q", got, passReviewCallerLimit, prompt)
	}
}

func TestCallersPastTheLimitAreCounted(t *testing.T) {
	prompt := callersTold(t, passReviewCallerLimit+1)
	if got := strings.Count(prompt, "cache/use.go:"); got != passReviewCallerLimit || !strings.Contains(prompt, "and 1 more") {
		t.Fatalf("named %d callers, want %d and one more counted: %q", got, passReviewCallerLimit, prompt)
	}
}

func TestAPassReviewIsToldOfItsOwnUnplannedFiles(t *testing.T) {
	e, marker, calls := verifying(t, spec.OutcomeApprove)
	if _, err := e.store.WriteNote(marker.ID, unplannedNote, "README\nearlier.go\n"); err != nil {
		t.Fatal(err)
	}
	passReviewed(t, e, marker.ID, "README")
	_, listed, _ := strings.Cut((*calls)[0].prompt, "the plan does not name\n")
	if listed != "README" {
		t.Fatalf("unplanned files told to the reviewer = %q, want only the one under review", listed)
	}
}

func TestAReviewRecordsWhatBecameOfTheFindingsBeforeIt(t *testing.T) {
	e, marker, _ := verifying(t, spec.OutcomeChanges, spec.OutcomeApprove, spec.OutcomeChanges, spec.OutcomeChanges, spec.OutcomeApprove)
	var got []string
	e.cfg.Events = func(_ string, data any) {
		if review, ok := data.(ReviewedData); ok {
			got = append(got, review.Kind+" "+review.Verdict+" "+review.Findings)
		}
	}
	passReviewed(t, e, marker.ID, "README")
	passReviewed(t, e, marker.ID, "README")
	writeFile(t, e.host.Cwd(), "README", "x\n1\n")
	passReviewed(t, e, marker.ID, "README")
	writeFile(t, e.host.Cwd(), "README", "x\n2\n")
	passReviewed(t, e, marker.ID, "README")
	writeFile(t, e.host.Cwd(), "README", "x\n3\n")
	passReviewed(t, e, marker.ID, "README")
	want := []string{"pass changes ", "pass approve withdrawn", "pass changes ", "pass changes repeated", "pass approve fixed"}
	if !slices.Equal(got, want) {
		t.Fatalf("reviews = %q, want %q", got, want)
	}
}

func TestPassReviewsAreSkippedOnlyWhileTheWholeChangeIsVerified(t *testing.T) {
	for _, verify := range []string{"true", "false"} {
		e, marker, calls := verifying(t, spec.OutcomeApprove, spec.OutcomeApprove)
		e.cfg.Setting = func(key string) string {
			if key == PassReviewSetting || key == CommitSetting {
				return "false"
			}
			return verify
		}
		passReviewed(t, e, marker.ID, "README")
		if skipped := len(*calls) == 0; skipped != (verify == "true") {
			t.Fatalf("verify %s: %d reviews of the pass", verify, len(*calls))
		}
		if verdict, pending := e.passVerdict(marker.ID); verdict != passApproved {
			t.Fatalf("verify %s: the next pass is held by %q", verify, pending)
		}
		handOff(t, e, doneHandoff)
		if len(*calls) != 1 {
			t.Fatalf("verify %s: %d reviews in all, want 1", verify, len(*calls))
		}
		if last := (*calls)[len(*calls)-1]; !strings.Contains(last.in.Diff, "\n+y\n") {
			t.Fatalf("verify %s: the review read %q, want the whole change", verify, last.in.Diff)
		}
	}
}

func TestReviewsThatKeepAskingForChangesStallTheStage(t *testing.T) {
	outcomes := slices.Repeat([]spec.Outcome{spec.OutcomeChanges}, passReviewReturns-1)
	outcomes = append(append(outcomes, spec.OutcomeApprove), slices.Repeat([]spec.Outcome{spec.OutcomeChanges}, passReviewReturns)...)
	e, marker, _ := verifying(t, outcomes...)
	for i := range outcomes {
		if e.implementStalled(marker.ID) {
			t.Fatalf("stalled after %d reviews, want %d changes in a row", i, passReviewReturns)
		}
		writeFile(t, e.host.Cwd(), "README", fmt.Sprintf("x\n%d\n", i))
		passReviewed(t, e, marker.ID, "README")
	}
	if !e.implementStalled(marker.ID) {
		t.Fatalf("%d reviews in a row asked for changes and the stage goes on", passReviewReturns)
	}
}
