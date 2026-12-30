package coding_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	must(t, err)
	if !res.IsError || res.Terminate {
		t.Fatalf("invalid handoff = %+v, want an error result that keeps the turn open", res)
	}
	for _, want := range []string{
		`missing heading "Evidence"`,
		"Required ## headings: Findings, Evidence, Open questions",
		"Allowed outcomes: advance, fast, done, blocked",
	} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("rejection text = %q, want %q", res.Text, want)
		}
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
	must(t, err)
	if !res.IsError || res.Terminate {
		t.Fatalf("fast handoff without a plan = %+v, want a rejection", res)
	}
	for _, want := range []string{
		`missing heading "Plan"`,
		"Required ## headings: Findings, Evidence, Open questions, Plan",
	} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("rejection text = %q, want %q", res.Text, want)
		}
	}
}

func TestHandoffRejectBudget(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"advance"}`)
	must(t, err)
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
	must(t, os.WriteFile(filepath.Join(e.project, "changed.go"), []byte("package changed\n"), 0o600))
	_, err := e.store.WriteNote(id, "touched.txt", "changed.go\n")
	must(t, err)
	res, err := e.execute("workflow_handoff", `{"markdown":"# Findings","outcome":"blocked"}`)
	must(t, err)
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

func TestMissingHandoffRepairsAgainAfterANewToolCall(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCurrentModel(&spec.Current{Provider: "fake", ID: "echo"})
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.pathCall("read", "retry.go")
	e.settle()
	if got := len(e.messages()) - base; got != 2 {
		t.Fatalf("repairs = %d, want a second after a new tool call", got)
	}
	e.expectMessage(e.repairMessage(), false)
	if st := e.readState(id); st.Escalated || st.Outcome != "" {
		t.Fatalf("state after a new tool call = %+v, want another repair", st)
	}
}

func TestMissingHandoffDoesNotRepairAgainForARepeatedToolCall(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCurrentModel(&spec.Current{Provider: "fake", ID: "echo"})
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	e.pathCall("read", "retry.go")
	e.settle()
	e.expectMessage(e.repairMessage(), false)
	e.pathCall("read", "retry.go")
	e.settle()
	if got := len(e.messages()) - base; got != 1 {
		t.Fatalf("repairs = %d, want no repair for a repeated tool call", got)
	}
	if st := e.readState(id); !st.Escalated {
		t.Fatalf("state after a repeated tool call = %+v, want the halt", st)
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

func TestMissingHandoffHonoursMaxNudgesDespiteNewToolCalls(t *testing.T) {
	models := testkit.TestPrefs()
	models.Presets = append(models.Presets, spec.Preset{Name: "fake", Match: []string{"fake/*"}, MaxNudges: new(2)})
	e := newEnvWithModels(t, models)
	e.fake.SetCurrentModel(&spec.Current{Provider: "fake", ID: "echo"})
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	e.settle()
	e.pathCall("read", "retry.go")
	e.settle()
	e.pathCall("read", "second.go")
	e.settle()
	if got := len(e.messages()) - base; got != 2 {
		t.Fatalf("repairs = %d, want maxNudges 2", got)
	}
	if st := e.readState(id); !st.Escalated {
		t.Fatalf("state after maxNudges repairs = %+v, want the halt", st)
	}
}

type repairEntry struct {
	ID      string `json:"id"`
	Stage   int    `json:"stage"`
	Attempt int    `json:"attempt"`
}

func TestMissingHandoffRepairsAfterARestartWithANewCall(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCurrentModel(&spec.Current{Provider: "fake", ID: "echo"})
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	saved := e.readState(id)
	e.fake.AppendEntry(workflow.HandoffRepairType, repairEntry{ID: id, Stage: saved.Stage, Attempt: saved.Attempt})
	e.pathCall("read", "retry.go")
	e.settle()
	if got := len(e.messages()) - base; got != 1 {
		t.Fatalf("repairs = %d, want a repair after a restart with a new tool call", got)
	}
	if st := e.readState(id); st.Escalated {
		t.Fatalf("state = %+v, want another repair", st)
	}
}

func TestMissingHandoffHaltsAfterARestartWithoutANewCall(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCurrentModel(&spec.Current{Provider: "fake", ID: "echo"})
	id := e.startResearch(startPrompt)
	base := len(e.messages())
	saved := e.readState(id)
	e.fake.AppendEntry(workflow.HandoffRepairType, repairEntry{ID: id, Stage: saved.Stage, Attempt: saved.Attempt})
	e.settle()
	if got := len(e.messages()) - base; got != 0 {
		t.Fatalf("messages = %d, want no repair without a new call", got)
	}
	if st := e.readState(id); !st.Escalated {
		t.Fatalf("state = %+v, want the halt", st)
	}
}

func TestAdvanceRequiresAcceptedOutput(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		e := newEnv(t)
		id := e.startResearch(startPrompt)
		e.advanceWithReceipt("advance")
		if err := e.store.Remove(e.store.ArtifactPath(id, 0)); err != nil {
			t.Fatal(err)
		}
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
		if err := e.store.WriteFile(e.store.ArtifactPath(id, 0), []byte("no headings here\n"), 0o600); err != nil {
			t.Fatal(err)
		}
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
	must(t, e.store.WriteFile(path, []byte("prior evidence"), 0o600))
	for range 3 {
		e.settle()
	}
	if got := e.readFile(path); got != "prior evidence" {
		t.Fatalf("overwritten output %q", got)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range e.events {
		if ev.Kind == coding.EventOutputAccepted {
			t.Fatal("accepted a nonexistent handoff")
		}
	}
}

func lastOutputAccepted(t *testing.T, e *env) coding.OutputAcceptedData {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, v := range slices.Backward(e.events) {
		if v.Kind != coding.EventOutputAccepted {
			continue
		}
		data, ok := v.Data.(coding.OutputAcceptedData)
		if !ok {
			t.Fatalf("output_accepted data = %T", v.Data)
		}
		return data
	}
	t.Fatal("no output_accepted event")
	return coding.OutputAcceptedData{}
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
