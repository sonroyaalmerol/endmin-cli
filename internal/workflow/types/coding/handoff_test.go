package coding_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestHandoffRejectsInvalidOutput(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"advance"}`)
	must.OK(t, err)
	if !res.IsError || res.Terminate {
		t.Fatalf("invalid handoff = %+v, want an error result that keeps the turn open", res)
	}
	for _, want := range []string{
		`missing heading "Evidence"`,
		"Required ## headings: Findings, Evidence, Open questions",
		"Allowed outcomes: advance, fast, done, blocked",
	} {
		must.Contain(t, res.Text, want)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, 0)); !os.IsNotExist(err) {
		t.Fatalf("a rejected handoff must not write the output: %v", err)
	}
	if st := e.readState(id); st.Outcome != "" {
		t.Fatalf("a rejected handoff must not record an outcome: %+v", st)
	}
}

func TestFastResearchRejectionListsPlanHeading(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	doc := handoffMarkdown(t, workflow.StageResearch, "# Findings")
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"fast"}`, doc))
	must.OK(t, err)
	if !res.IsError || res.Terminate {
		t.Fatalf("fast handoff without a plan = %+v, want a rejection", res)
	}
	for _, want := range []string{
		`missing heading "Plan"`,
		"Required ## headings: Findings, Evidence, Open questions, Plan",
	} {
		must.Contain(t, res.Text, want)
	}
}

func TestHandoffRejectBudget(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"advance"}`)
	must.OK(t, err)
	if !res.IsError {
		t.Fatalf("first refusal = %+v, want a rejection", res)
	}
	_, err = e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"advance"}`)
	expectError(t, err, workflow.ErrHandoffBudget)
}

func TestHandoffRejectBudgetAllowsTheSameProblemOnANewTree(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	id := e.marker().ID
	if res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"blocked"}`); err != nil || !res.IsError {
		t.Fatalf("first refusal = %+v %v, want a rejection", res, err)
	}
	must.OK(t, os.WriteFile(filepath.Join(e.project, "changed.go"), []byte("package changed\n"), 0o600))
	_, err := e.store.WriteNote(id, "touched.txt", "changed.go\n")
	must.OK(t, err)
	res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"blocked"}`)
	must.OK(t, err)
	if !res.IsError || strings.Contains(res.Text, workflow.ErrHandoffBudget) {
		t.Fatalf("same problem on a new tree = %+v, want a rejection", res)
	}
}

func TestMissingHandoffWaitsForGuidance(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.settle()
	e.settle()
	if len(e.messages()) != base+1 {
		t.Fatal("unexpected advance after missing handoff")
	}
	if st := e.readState(id); st.Outcome != "" || !st.Escalated || st.Recoveries != 0 || st.Stage != workflow.StageResearch {
		t.Fatalf("state = %+v", st)
	}
	e.expectStatus("Endmin " + id + ": needs operator guidance")
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyHaltWithoutHandoffFmt, e.store.ArtifactPath(id, 0)))
}

func TestHandoffRepairsAreScopedToTheStageAttempt(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.advanceWithReceipt("blocked")
	e.nextAuto()
	e.expectNotify("info", "Research was blocked. Starting recovery pass 1 in Research.")
	e.beginStage()
	saved := e.readState(id)
	for range 3 {
		e.fake.AppendEntry(workflow.HandoffRepairType, repairEntry{ID: id, Stage: saved.Stage, Attempt: saved.Attempt - 1})
	}
	e.fake.AppendEntry(workflow.HandoffRepairType, map[string]any{"id": id, "stage": saved.Stage})
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	quiet := len(e.messages())
	e.settle()
	if len(e.messages()) != quiet {
		t.Fatalf("old repairs must not consume the new attempt's repair: %+v", e.messages()[quiet:])
	}
	if st := e.readState(id); !st.Escalated {
		t.Fatalf("state after the exhausted attempt = %+v, want the halt", st)
	}
}

func TestMissingHandoffHonoursZeroMaxNudges(t *testing.T) {
	models := testkit.TestPrefs()
	models.Presets = append(models.Presets, spec.Preset{Name: "fake", Match: []string{"fake/*"}, MaxNudges: new(0)})
	e := newEnvWithModels(t, models)
	e.fake.SetCurrentModel(&spec.Current{Provider: "fake", ID: "echo"})
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	e.settle()
	if got := len(e.messages()) - base; got != 0 {
		t.Fatalf("messages after settle = %d, want no repair with maxNudges 0", got)
	}
	if st := e.readState(id); !st.Escalated {
		t.Fatalf("state with maxNudges 0 = %+v, want the halt", st)
	}
}

type repairEntry struct {
	ID      string `json:"id"`
	Stage   int    `json:"stage"`
	Attempt int    `json:"attempt"`
}

func TestAdvanceRequiresAcceptedOutput(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.advanceWithReceipt("advance")
		must.OK(t, e.store.Remove(e.store.ArtifactPath(id, 0)))
		e.nextAuto()
		e.expectNotify("warning", "Cannot advance the workflow: pipeline: no accepted output: research")
		if st := e.readState(id); st.Outcome != "" || st.Stage != workflow.StageResearch {
			t.Fatalf("state after a refused advance = %+v", st)
		}
		e.expectMessage(e.repairMessage(), false)
	})
	t.Run("corrupt file", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.advanceWithReceipt("advance")
		must.OK(t, e.store.WriteFile(e.store.ArtifactPath(id, 0), []byte("no headings here\n"), 0o600))
		e.nextAuto()
		if got := e.lastNotify(); got.Level != "warning" || !strings.Contains(got.Message, "Cannot advance the workflow: pipeline: invalid output: research") {
			t.Fatalf("notify = %+v", got)
		}
		if st := e.readState(id); st.Outcome != "" {
			t.Fatalf("state = %+v, want the stage re-opened", st)
		}
		e.expectMessage(e.repairMessage(), false)
	})
}

func TestDescribeNarrowsHandoffOutcomes(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	if got := handoffEnum(t, e.engine.Describe()); !equalStrings(got, []string{"advance", "fast", "done", "blocked"}) {
		t.Fatalf("research outcome enum = %v", got)
	}
	e.advanceTo(workflow.StagePlan)
	if got := handoffEnum(t, e.engine.Describe()); !equalStrings(got, []string{"advance", "blocked"}) {
		t.Fatalf("design outcome enum = %v", got)
	}
	e.advanceTo(workflow.StageExecute)
	outcome := handoffOutcome(t, e.engine.Describe())
	if !equalStrings(outcome.Enum, []string{"done", "blocked"}) {
		t.Fatalf("execute outcome enum = %v", outcome.Enum)
	}
	if strings.Contains(outcome.Description, "advance") {
		t.Fatalf("execute outcome description = %q", outcome.Description)
	}
	if !strings.Contains(outcome.Description, "done") || !strings.Contains(outcome.Description, "blocked") {
		t.Fatalf("execute outcome description = %q", outcome.Description)
	}
}

func TestMissingHandoffPreservesPreviousOutput(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	path := e.store.ArtifactPath(id, workflow.StageResearch)
	must.OK(t, e.store.WriteFile(path, []byte("prior evidence"), 0o600))
	for range 3 {
		e.settle()
	}
	must.Equal(t, e.readFile(path), "prior evidence")
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range e.events {
		if ev.Kind == coding.EventOutputAccepted {
			t.Fatal("accepted a nonexistent handoff")
		}
	}
}

func handoffOutcome(t *testing.T, desc adapter.Description) schema {
	t.Helper()
	for _, spec := range desc.Tools {
		if spec.Name != "workflow_handoff" {
			continue
		}
		return parseSchema(t, spec.Parameters).Properties["outcome"]
	}
	t.Fatal("workflow_handoff missing from the description")
	return schema{}
}

func handoffEnum(t *testing.T, desc adapter.Description) []string {
	t.Helper()
	return handoffOutcome(t, desc).Enum
}

func equalStrings(a, b []string) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}

func TestWorkflowHandoffReadResolvesStagesByName(t *testing.T) {
	e := newEnv(t)
	if _, err := e.execute(memorytool.HandoffName, `{}`); err == nil {
		t.Fatal("read a handoff with no active stage")
	}
	e.startResearch(startPrompt)
	if _, err := e.execute(memorytool.HandoffName, `{}`); err == nil || err.Error() != memorytool.ErrNoHandoffYet {
		t.Fatalf("research default = %v, want %q", err, memorytool.ErrNoHandoffYet)
	}
	e.advanceTo(workflow.StagePlan)
	latest, err := e.execute(memorytool.HandoffName, `{}`)
	if err != nil || !strings.Contains(latest.Text, "Handoff research") {
		t.Fatalf("default = %+v, %v; want the research handoff", latest, err)
	}
	research, err := e.execute(memorytool.HandoffName, `{"stage":"research"}`)
	if err != nil || !strings.Contains(research.Text, "Handoff research") {
		t.Fatalf("research = %+v, %v", research, err)
	}
	if _, err := e.execute(memorytool.HandoffName, `{"stage":"review"}`); err == nil {
		t.Fatal("an unknown stage was accepted")
	}
}

func TestSavedHandoffDropsQueuedSteering(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	before := e.fake.SteeringDrops
	e.advanceWithReceipt("advance")
	if e.fake.SteeringDrops == before {
		t.Fatal("a saved handoff must drop the steering queued for its stage")
	}
}

// A step is a settled turn, or the file a turn read before it.
func TestAMissingHandoffIsRepairedWhileTheModelMakesNewCalls(t *testing.T) {
	const settle = ""
	for name, tc := range map[string]struct {
		nudges    int
		restarted bool
		steps     []string
		repairs   int
		halted    bool
	}{
		"a new call":                      {steps: []string{settle, "a.go", settle}, repairs: 2},
		"the same call":                   {steps: []string{"a.go", settle, "a.go", settle}, repairs: 1, halted: true},
		"new calls past the most nudges":  {nudges: 2, steps: []string{settle, "a.go", settle, "b.go", settle}, repairs: 2, halted: true},
		"after a restart, a new call":     {restarted: true, steps: []string{"a.go", settle}, repairs: 1},
		"after a restart, without a call": {restarted: true, steps: []string{settle}, halted: true},
	} {
		t.Run(name, func(t *testing.T) {
			models := testkit.TestPrefs()
			if tc.nudges > 0 {
				models.Presets = append(models.Presets, spec.Preset{Name: "fake", Match: []string{"fake/*"}, MaxNudges: &tc.nudges})
			}
			e := newEnvWithModels(t, models)
			e.fake.SetCurrentModel(&spec.Current{Provider: "fake", ID: "echo"})
			id := e.startResearch(startPrompt)
			base := len(e.messages())
			if tc.restarted {
				saved := e.readState(id)
				e.fake.AppendEntry(workflow.HandoffRepairType, repairEntry{ID: id, Stage: saved.Stage, Attempt: saved.Attempt})
			}
			for _, step := range tc.steps {
				if step == settle {
					e.settle()
				} else {
					e.pathCall("read", step)
				}
			}
			must.Equal(t, len(e.messages())-base, tc.repairs)
			if tc.repairs > 0 {
				e.expectMessage(e.repairMessage(), false)
			}
			if st := e.readState(id); st.Escalated != tc.halted {
				t.Fatalf("state = %+v, want halted %v", st, tc.halted)
			}
		})
	}
}
