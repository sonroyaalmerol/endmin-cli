package flow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

var testContract = prompt.New("flow/test", "Do the work.")

func testStages() []Stage {
	return []Stage{
		{Name: "research", Contract: testContract, Routes: map[spec.Outcome]string{
			spec.OutcomeAdvance: "plan", spec.OutcomeFast: "execute", spec.OutcomeDone: End, spec.OutcomeBlocked: Recover,
		}},
		{Name: "draft", Now: "plan"},
		{Name: "plan", Contract: testContract, Questions: 8, Routes: map[spec.Outcome]string{
			spec.OutcomeAdvance: "execute", spec.OutcomeBlocked: Recover,
		}},
		{Name: "execute", Contract: testContract, Routes: map[spec.Outcome]string{
			spec.OutcomeDone: End, spec.OutcomeBlocked: Recover,
		}},
	}
}

func defined(t *testing.T, recovery string, stages []Stage) *Definition {
	t.Helper()
	d, err := New(Definition{Recovery: recovery, Stages: stages})
	must.OK(t, err)
	return d
}

func TestAFormerStageKeepsItsPlaceAndItsWorkGoesToAnother(t *testing.T) {
	d := defined(t, "research", testStages())
	if got := d.Names(); !slices.Equal(got, []string{"research", "plan", "execute"}) {
		t.Fatalf("Names() = %v, want the stages a run goes through", got)
	}
	if d.Valid(1) || d.Valid(-1) || d.Valid(4) || !d.Valid(2) {
		t.Fatal("Valid must refuse the former stage and places outside the workflow only")
	}
	if n, ok := d.Index("draft"); !ok || n != 2 {
		t.Fatalf("Index(draft) = %d %t, want plan", n, ok)
	}
	if n, ok := d.Index("nope"); ok || n != -1 {
		t.Fatalf("Index(nope) = %d %t, want none", n, ok)
	}
	if got := d.Stages[3].Folder; got != "04_execute" {
		t.Fatalf("folder = %q, want its place counted with the former stage", got)
	}
}

func TestRoutesSayWhatComesNextAndWhatCameBefore(t *testing.T) {
	d := defined(t, "research", testStages())
	for _, tc := range []struct {
		stage   int
		outcome spec.Outcome
		next    int
		opens   bool
	}{
		{0, spec.OutcomeAdvance, 2, true},
		{0, spec.OutcomeFast, 3, true},
		{0, spec.OutcomeDone, -1, false},
		{2, spec.OutcomeAdvance, 3, true},
		{2, spec.OutcomeDone, -1, false},
		{3, spec.OutcomeBlocked, -1, false},
	} {
		if next, opens := d.Next(tc.stage, tc.outcome); next != tc.next || opens != tc.opens {
			t.Errorf("Next(%d, %s) = %d %t, want %d %t", tc.stage, tc.outcome, next, opens, tc.next, tc.opens)
		}
	}
	for stage, want := range map[int]int{0: -1, 2: 0, 3: 2} {
		if got := d.Prior(stage); got != want {
			t.Errorf("Prior(%d) = %d, want %d", stage, got, want)
		}
	}
	graph := d.Graph()
	if to, err := graph.Next("plan", spec.VerdictAccept, spec.OutcomeBlocked); err != nil || to != "research" {
		t.Fatalf("plan blocked = %q %v, want the recovery stage", to, err)
	}
	if to, err := graph.Next("execute", spec.VerdictAccept, spec.OutcomeDone); err != nil || to != "" {
		t.Fatalf("execute done = %q %v, want the end", to, err)
	}
}

func TestNewRefusesADefinitionThatDoesNotHoldTogether(t *testing.T) {
	for _, tc := range []struct {
		name, recovery string
		change         func([]Stage)
		want           string
	}{
		{"recovery", "nope", func([]Stage) {}, `recovery stage "nope"`},
		{"twice", "research", func(s []Stage) { s[3].Name = "plan" }, "two stages"},
		{"former", "research", func(s []Stage) { s[1].Now = "nope" }, `done by "nope"`},
		{"contract", "research", func(s []Stage) { s[2].Contract = nil }, "no contract"},
		{"schema", "research", func(s []Stage) { s[2].Name, s[1].Now, s[0].Routes[spec.OutcomeAdvance] = "other", "other", "other" }, "no headings"},
		{"target", "research", func(s []Stage) { s[2].Routes[spec.OutcomeAdvance] = "draft" }, `leads to "draft"`},
		{"missing", "research", func(s []Stage) { delete(s[2].Routes, spec.OutcomeBlocked) }, "leads nowhere"},
		{"unknown", "research", func(s []Stage) { s[2].Routes["maybe"] = End }, `"maybe" is not an outcome`},
		{"unreachable", "research", func(s []Stage) { s[0].Routes[spec.OutcomeAdvance] = "execute" }, "no stage advances to it"},
		{"extra", "research", func(s []Stage) { s[2].Routes[spec.OutcomeDone] = End }, "not in its handoff schema"},
	} {
		stages := testStages()
		tc.change(stages)
		if _, err := New(Definition{Recovery: tc.recovery, Stages: stages}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to hold %q", tc.name, err, tc.want)
		}
	}
}
