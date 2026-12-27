package spec

import (
	"slices"
	"testing"
)

func TestStepsSplitAPlanAtItsStepMarks(t *testing.T) {
	for _, tc := range []struct {
		name, plan string
		want       []string
	}{
		{"headings", "## Steps\n\nIntro.\n\n### 1. Add the flag\nIn cmd.go.\n\n### 2. Test it\n- cmd_test.go\n\n## Verification\ngo test\n", []string{"### 1. Add the flag\nIn cmd.go.", "### 2. Test it\n- cmd_test.go"}},
		{"numbered", "## Steps\n1. Add the flag\n   - cmd.go:10\n2) Test it\n\n## Risks\nnone\n", []string{"1. Add the flag\n   - cmd.go:10", "2) Test it"}},
		{"bullets", "## Steps\n- Add the flag\n  in cmd.go\n- Test it\n", []string{"- Add the flag\n  in cmd.go", "- Test it"}},
		{"fenced marks stay in their step", "## Steps\n1. Write\n```\n2. not a step\n```\n2. Test\n", []string{"1. Write\n```\n2. not a step\n```", "2. Test"}},
		{"prose", "## Steps\nDo everything at once.\n", nil},
		{"no section", "## Verification\ngo test\n", nil},
	} {
		if got := Steps(tc.plan); !slices.Equal(got, tc.want) {
			t.Errorf("%s: steps = %q, want %q", tc.name, got, tc.want)
		}
	}
}

const briefShared = "# Plan\n\nKeep the cache bounded.\n\n## Steps\n\nRun go test after each step.\n\n"

func TestStepBriefKeepsTheSharedTextAndOnlyTheAssignedStep(t *testing.T) {
	for _, tc := range []struct{ name, first, second string }{
		{"headings", "### Step 1: Add alpha\nIn alpha.go.", "### Step 2: Add beta\n#### Tests\nbeta_test.go"},
		{"numbered", "1. Add alpha\n   - alpha.go", "2. Add beta\n   - beta.go"},
	} {
		plan := briefShared + tc.first + "\n\n" + tc.second + "\n\n## Risks\nraces\n"
		got, ok := StepBrief(plan, tc.second)
		want := briefShared + tc.second + "\n\n## Risks\nraces"
		if !ok || got != want {
			t.Errorf("%s: brief = %q, %v, want %q without the other step", tc.name, got, ok, want)
		}
	}
}

func TestStepBriefRefusesAPlanWithUnclearStepBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, plan, step string }{
		{"bullets", "## Steps\n- Add alpha\n- Add beta\n", "- Add beta"},
		{"unnumbered headings", "## Steps\n### Parser\nAdd alpha.\n### Printer\nAdd beta.\n", "### Printer\nAdd beta."},
		{"numbering restarts", "## Steps\n1. Add alpha\nThen:\n1. Add beta\n", "1. Add beta"},
		{"text after the list", "## Steps\n1. Add alpha\n2. Add beta\n\nBoth need a test.\n", "1. Add alpha"},
		{"two step sections", "## Steps\n1. Add alpha\n## Steps\n1. Add beta\n", "1. Add alpha"},
		{"unknown step", "## Steps\n1. Add alpha\n", "1. Add gamma"},
		{"no section", "## Risks\nnone\n", "1. Add alpha"},
	} {
		if got, ok := StepBrief(tc.plan, tc.step); ok {
			t.Errorf("%s: brief = %q, want a refusal so the worker gets the full plan", tc.name, got)
		}
	}
}

func TestStepBriefKeepsAFencedExampleBeforeTheStepsWhole(t *testing.T) {
	shared := "## Steps\n```\n1. example\n```\n"
	got, ok := StepBrief(shared+"1. Add alpha\n2. Add beta\n", "2. Add beta")
	if want := shared + "2. Add beta"; !ok || got != want {
		t.Errorf("brief = %q, %v, want %q with the whole fence", got, ok, want)
	}
}
