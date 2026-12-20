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
