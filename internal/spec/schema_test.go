package spec

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func validMarkdown(schema Schema) string {
	headings := slices.Clone(schema.Headings)
	for _, outcome := range slices.Sorted(maps.Keys(schema.OutcomeHeadings)) {
		for _, heading := range schema.OutcomeHeadings[outcome] {
			if !slices.Contains(headings, heading) {
				headings = append(headings, heading)
			}
		}
	}
	lines := []string{"# " + schema.Name, ""}
	for _, heading := range headings {
		lines = append(lines, "## "+heading, "", "Substantive "+heading+" text.", "")
	}
	return strings.Join(lines, "\n")
}

func hasCode(violations []Violation, code ViolationCode) bool {
	for _, violation := range violations {
		if violation.Code == code {
			return true
		}
	}
	return false
}

func requireCode(t *testing.T, violations []Violation, code ViolationCode) Violation {
	t.Helper()
	for _, violation := range violations {
		if violation.Code == code {
			return violation
		}
	}
	t.Fatalf("violations = %+v, want code %q", violations, code)
	return Violation{}
}

func firstDisallowed(schema Schema) Outcome {
	for _, candidate := range []Outcome{OutcomeAdvance, OutcomeDone, OutcomeBlocked, OutcomeApprove, OutcomeChanges} {
		if !slices.Contains(schema.Outcomes, candidate) {
			return candidate
		}
	}
	return ""
}

func TestValidateAcceptsEveryAllowedOutcome(t *testing.T) {
	for _, stage := range slices.Sorted(maps.Keys(defaultSchemas)) {
		schema, ok := LookupSchema(stage)
		if !ok {
			t.Fatalf("Lookup(%q) missing", stage)
		}
		markdown := validMarkdown(schema)
		for _, outcome := range schema.Outcomes {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown})
			if len(got) != 0 {
				t.Errorf("%s/%s: violations = %+v, want none", stage, outcome, got)
			}
		}
	}
}

func TestValidateReportsEveryViolationCode(t *testing.T) {
	for _, stage := range slices.Sorted(maps.Keys(defaultSchemas)) {
		schema, ok := LookupSchema(stage)
		if !ok {
			t.Fatalf("Lookup(%q) missing", stage)
		}
		outcome := schema.Outcomes[0]
		markdown := validMarkdown(schema)
		t.Run(string(stage)+"/empty", func(t *testing.T) {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: " \n\t\n"})
			if len(got) != 1 {
				t.Fatalf("violations = %+v, want exactly empty", got)
			}
			requireCode(t, got, ViolationEmpty)
		})
		t.Run(string(stage)+"/utf8", func(t *testing.T) {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown + string([]byte{0xff, 0xfe})})
			requireCode(t, got, ViolationUTF8)
		})
		t.Run(string(stage)+"/oversize", func(t *testing.T) {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown + strings.Repeat("x", schema.MaxBytes)})
			violation := requireCode(t, got, ViolationOversize)
			if !strings.Contains(violation.Detail, "limit is 16384") {
				t.Fatalf("oversize detail = %q", violation.Detail)
			}
		})
		t.Run(string(stage)+"/outcome", func(t *testing.T) {
			disallowed := firstDisallowed(schema)
			got := schema.Validate(StageOutput{Stage: stage, Outcome: disallowed, Markdown: markdown})
			violation := requireCode(t, got, ViolationOutcome)
			if !strings.Contains(violation.Detail, string(disallowed)) || !strings.Contains(violation.Detail, schema.Name) {
				t.Fatalf("outcome detail = %q", violation.Detail)
			}
		})
		if len(schema.Headings) == 0 {
			continue
		}
		heading := schema.Headings[0]
		t.Run(string(stage)+"/missing_heading", func(t *testing.T) {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: "## " + schema.Headings[1] + "\n\nSubstantive text.\n"})
			violations := 0
			for _, violation := range got {
				if violation.Code == ViolationMissingHeading {
					violations++
				}
			}
			if violations != len(schema.Headings)-1 {
				t.Fatalf("missing heading count = %d, want %d (%+v)", violations, len(schema.Headings)-1, got)
			}
			violation := requireCode(t, got, ViolationMissingHeading)
			if !strings.Contains(violation.Detail, heading) {
				t.Fatalf("missing heading detail = %q, want %q", violation.Detail, heading)
			}
		})
		t.Run(string(stage)+"/empty_section", func(t *testing.T) {
			markdown := "## " + heading + "\n\n"
			for _, other := range schema.Headings[1:] {
				markdown += "## " + other + "\n\nSubstantive text.\n\n"
			}
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown})
			violation := requireCode(t, got, ViolationEmptySection)
			if !strings.Contains(violation.Detail, heading) {
				t.Fatalf("empty section detail = %q, want %q", violation.Detail, heading)
			}
		})
		t.Run(string(stage)+"/transcript", func(t *testing.T) {
			var lines []string
			for _, heading := range schema.Headings {
				lines = append(lines, "## "+heading, "", `{"tool":"read","input":{"path":"main.go"}}`, "")
			}
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: strings.Join(lines, "\n")})
			violation := requireCode(t, got, ViolationTranscript)
			if violation.Detail != "output contains only tool transcripts" {
				t.Fatalf("transcript detail = %q", violation.Detail)
			}
		})
		t.Run(string(stage)+"/transcript_fenced", func(t *testing.T) {
			var lines []string
			for _, heading := range schema.Headings {
				lines = append(lines, "## "+heading, "", "```json", `{"tool":"read"}`, "```", "")
			}
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: strings.Join(lines, "\n")})
			requireCode(t, got, ViolationTranscript)
		})
	}
}

func TestValidateMatchesHeadingsCaseInsensitivelyAndTrimmed(t *testing.T) {
	schema, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	markdown := "# Research\n\n##   findings  \n\nProse.\n\n## EVIDENCE\n\nProse.\n\n## Open Questions\n\nProse.\n"
	if got := schema.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: markdown}); len(got) != 0 {
		t.Fatalf("violations = %+v, want none", got)
	}
}

func TestValidateIgnoresDeeperHeadingsAndFencedHeadings(t *testing.T) {
	schema, ok := LookupSchema(StageBrief)
	if !ok {
		t.Fatal("brief schema missing")
	}
	if len(schema.Headings) != 0 {
		t.Fatalf("brief headings = %v, want none", schema.Headings)
	}
	research, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	markdown := "### Findings\n\nProse.\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"
	if got := research.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: markdown}); !hasCode(got, ViolationMissingHeading) {
		t.Fatalf("violations = %+v, want missing_heading for Findings", got)
	}
	fenced := "```\n## Findings\n```\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"
	if got := research.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: fenced}); !hasCode(got, ViolationMissingHeading) {
		t.Fatalf("violations = %+v, want missing_heading for a fenced heading", got)
	}
}

func TestValidateAcceptsProseBesideTranscripts(t *testing.T) {
	schema, ok := LookupSchema(StageDiscover)
	if !ok {
		t.Fatal("discover schema missing")
	}
	markdown := "## Findings\n\nProse.\n\n## Paths\n\n" + `{"tool":"read","input":{"path":"main.go"}}` + "\n"
	if got := schema.Validate(StageOutput{Stage: StageDiscover, Outcome: OutcomeAdvance, Markdown: markdown}); len(got) != 0 {
		t.Fatalf("violations = %+v, want none", got)
	}
	markdown = "## Findings\n\n```\nprose\n```\n\n## Paths\n\nProse.\n"
	if got := schema.Validate(StageOutput{Stage: StageDiscover, Outcome: OutcomeAdvance, Markdown: markdown}); len(got) != 0 {
		t.Fatalf("violations = %+v, want none for one fenced section", got)
	}
}

func TestValidateIsDeterministic(t *testing.T) {
	schema, ok := LookupSchema(StageDesign)
	if !ok {
		t.Fatal("design schema missing")
	}
	markdown := "## Risks\n\nProse.\n"
	out := StageOutput{Stage: StageDesign, Outcome: OutcomeChanges, Markdown: markdown + strings.Repeat("x", schema.MaxBytes)}
	first := schema.Validate(out)
	second := schema.Validate(out)
	if !slices.Equal(first, second) {
		t.Fatalf("Validate is not deterministic:\nfirst:  %+v\nsecond: %+v", first, second)
	}
	want := []string{
		fmt.Sprintf("output is %d bytes; the limit is %d", len(out.Markdown), schema.MaxBytes),
		`missing heading "Approach"`,
		`missing heading "Alternatives"`,
		`missing heading "Acceptance criteria"`,
		`outcome "changes" not allowed in design (allowed: advance, blocked)`,
	}
	got := make([]string, len(first))
	for i, violation := range first {
		got[i] = violation.Detail
	}
	if !slices.Equal(got, want) {
		t.Fatalf("details = %v, want %v", got, want)
	}
}

func TestOutcomeEnum(t *testing.T) {
	schema, ok := LookupSchema(StageReview)
	if !ok {
		t.Fatal("review schema missing")
	}
	want := []string{"approve", "changes", "blocked"}
	if got := schema.OutcomeEnum(); !slices.Equal(got, want) {
		t.Fatalf("OutcomeEnum() = %v, want %v", got, want)
	}
}

func TestLookupCoversEveryStage(t *testing.T) {
	for _, stage := range slices.Sorted(maps.Keys(defaultSchemas)) {
		schema, ok := LookupSchema(stage)
		if !ok {
			t.Fatalf("Lookup(%q) missing", stage)
		}
		if schema.Name != string(stage) || schema.File == "" || schema.MaxBytes == 0 {
			t.Fatalf("schema for %q = %+v", stage, schema)
		}
		if len(schema.Outcomes) == 0 {
			t.Fatalf("schema for %q has no outcomes", stage)
		}
	}
	if _, ok := LookupSchema(StageID("nope")); ok {
		t.Fatal("Lookup(\"nope\") unexpectedly found a schema")
	}
}
