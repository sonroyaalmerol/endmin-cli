package spec

import (
	"strings"
	"testing"
)

func TestInputStringGolden(t *testing.T) {
	in := StageInput{
		Task: "  rewrite the retry loop  ",
		Prev: []StageRef{
			{Stage: StageResearch, Path: "/runs/run-a/01_research/output/research.md"},
			{Stage: StageDesign, Path: "/runs/run-a/02_design/output/design.md"},
		},
		Notes:     []string{" add retry tests ", "", "  "},
		Overrides: "  no commits  ",
	}
	want := strings.Join([]string{
		"Task: rewrite the retry loop",
		"Previous outputs:",
		"- research: /runs/run-a/01_research/output/research.md",
		"- design: /runs/run-a/02_design/output/design.md",
		"Notes:",
		"- add retry tests",
		"Overrides:",
		"no commits",
	}, "\n")
	if got := in.String(); got != want {
		t.Fatalf("String() mismatch\ngot:  %q\nwant: %q", got, want)
	}
	if again := in.String(); again != want {
		t.Fatalf("String() is not deterministic: %q", again)
	}
}

func TestInputStringOmitsEmptySections(t *testing.T) {
	want := "Task: audit the scheduler"
	if got := (StageInput{Task: " audit the scheduler "}).String(); got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	in := StageInput{Task: "x", Notes: []string{"  ", ""}, Overrides: " \t\n"}
	if got := in.String(); got != "Task: x" {
		t.Fatalf("String() = %q, want %q", got, "Task: x")
	}
}

func TestInputStringListsPathsOnly(t *testing.T) {
	in := StageInput{
		Task: "continue",
		Prev: []StageRef{{Stage: StagePlan, Path: "/runs/run-b/03_plan/output/plan.md"}},
	}
	got := in.String()
	if strings.Contains(got, "##") || strings.Contains(got, "Steps") {
		t.Fatalf("String() leaked handoff content: %q", got)
	}
	if !strings.Contains(got, "/runs/run-b/03_plan/output/plan.md") {
		t.Fatalf("String() dropped the previous output path: %q", got)
	}
}
