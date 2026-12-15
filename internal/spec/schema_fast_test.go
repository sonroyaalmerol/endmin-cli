package spec

import (
	"strings"
	"testing"
)

func TestValidateOutcomeHeadings(t *testing.T) {
	research, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	base := "## Findings\n\nProse.\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"
	cases := []struct {
		name     string
		schema   Schema
		outcome  Outcome
		markdown string
		want     ViolationCode
	}{
		{
			name:     "research fast with plan",
			schema:   research,
			outcome:  OutcomeFast,
			markdown: base + "\n## Plan\n\nChange retry.go:44 to 45, then go test ./....\n",
		},
		{
			name:     "research fast without plan",
			schema:   research,
			outcome:  OutcomeFast,
			markdown: base,
			want:     ViolationMissingHeading,
		},
		{
			name:     "research fast with empty plan",
			schema:   research,
			outcome:  OutcomeFast,
			markdown: base + "\n## Plan\n\n \n",
			want:     ViolationEmptySection,
		},
		{
			name:     "research advance without plan",
			schema:   research,
			outcome:  OutcomeAdvance,
			markdown: base,
		},
		{
			name:     "design fast",
			schema:   mustLookup(t, StageDesign),
			outcome:  OutcomeFast,
			markdown: validMarkdown(mustLookup(t, StageDesign)),
			want:     ViolationOutcome,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.schema.Validate(StageOutput{Stage: StageID(tc.schema.Name), Outcome: tc.outcome, Markdown: tc.markdown})
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("violations = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("violations = %+v, want exactly %q", got, tc.want)
			}
			if got[0].Code != tc.want {
				t.Fatalf("violation = %+v, want code %q", got[0], tc.want)
			}
		})
	}
}

func TestValidateOutcomeHeadingDetail(t *testing.T) {
	research, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	base := "## Findings\n\nProse.\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"
	got := research.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeFast, Markdown: base})
	if len(got) != 1 || got[0].Detail != `missing heading "Plan"` {
		t.Fatalf("violations = %+v", got)
	}
	got = research.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeFast, Markdown: base + "\n## Plan\n\n"})
	if len(got) != 1 || !strings.Contains(got[0].Detail, `section "Plan" is empty`) {
		t.Fatalf("violations = %+v", got)
	}
}

func mustLookup(t *testing.T, stage StageID) Schema {
	t.Helper()
	schema, ok := LookupSchema(stage)
	if !ok {
		t.Fatalf("Lookup(%q) missing", stage)
	}
	return schema
}
