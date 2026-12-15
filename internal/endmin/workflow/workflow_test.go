package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"io/fs"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestPresetBehavior(t *testing.T) {
	for _, tc := range []struct {
		s       string
		lenient bool
		want    Outcome
	}{{"advance", false, OutcomeAdvance}, {"fast", false, OutcomeFast}, {"Blocked", false, ""}, {"bogus", false, ""}, {" Blocked ", true, OutcomeBlocked}, {" FAST ", true, OutcomeFast}, {`"done"`, true, OutcomeDone}, {"`advance`", true, OutcomeAdvance}, {"bogus", true, ""}} {
		got, ok := ParseOutcome(tc.s, tc.lenient)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%+v: %q %t", tc, got, ok)
		}
	}
	if NormalizeEnum(" ' DESIGN ' ", true) != "design" || NormalizeEnum(" ' DESIGN ' ", false) != " ' DESIGN ' " {
		t.Fatal("stage normalization")
	}
	const task = "harden the auth middleware against replay"
	if ShouldStartWorkflowWith(task, nil) || !ShouldStartWorkflowWith(task, []string{"harden"}) {
		t.Fatal("extra verb selection")
	}
}

func TestGuardrails_StagesAndJumpProblem(t *testing.T) {
	if MaxRecoveries != 2 {
		t.Fatalf("MaxRecoveries = %d, want 2", MaxRecoveries)
	}
	if MaxNudges != 2 {
		t.Fatalf("MaxNudges = %d, want 2", MaxNudges)
	}
	wantStages := []string{"research", "design", "plan", "execute"}
	if !slices.Equal(StageNames, wantStages) {
		t.Fatalf("StageNames = %v, want %v", StageNames, wantStages)
	}

	if got := JumpProblem(1, 1, new("x")); !strings.Contains(got, "current stage") || got != ErrJumpCurrentStage {
		t.Fatalf("JumpProblem(1, 1, x) = %q, want %q", got, ErrJumpCurrentStage)
	}
	wantSkip := "Skipping ahead needs a brief: write what Execute should rely on (findings, decisions, the plan) so it replaces the skipped handoffs."
	if got := JumpProblem(0, 3, nil); !strings.Contains(got, "needs a brief") || got != wantSkip {
		t.Fatalf("JumpProblem(0, 3, nil) = %q, want %q", got, wantSkip)
	}
	if got := JumpProblem(0, 3, new("  ")); !strings.Contains(got, "needs a brief") || got != wantSkip {
		t.Fatalf("JumpProblem(0, 3, blank) = %q, want %q", got, wantSkip)
	}
	if got := JumpProblem(0, 3, new("Change retry to 45")); got != "" {
		t.Fatalf("JumpProblem(0, 3, brief) = %q, want empty", got)
	}
	if got := JumpProblem(3, 1, nil); got != "" {
		t.Fatalf("JumpProblem(3, 1, nil) = %q, want empty", got)
	}
	if got := JumpProblem(2, 0, new("redo with ownership focus")); got != "" {
		t.Fatalf("JumpProblem(2, 0, brief) = %q, want empty", got)
	}
}

func TestGuardrails_PlanTransition(t *testing.T) {
	cases := []struct {
		stage      int
		outcome    Outcome
		recoveries int
		override   bool
		want       Transition
	}{
		{0, OutcomeAdvance, 0, false, Transition{Kind: TransitionAdvance, Stage: 1}},
		{0, OutcomeFast, 0, false, Transition{Kind: TransitionAdvance, Stage: 3}},
		{2, OutcomeAdvance, 0, false, Transition{Kind: TransitionAdvance, Stage: 3}},
		{0, OutcomeDone, 0, false, Transition{Kind: TransitionFinish}},
		{3, OutcomeAdvance, 0, false, Transition{Kind: TransitionFinish}},
		{3, OutcomeBlocked, 0, false, Transition{Kind: TransitionRecover}},
		{3, OutcomeBlocked, 1, false, Transition{Kind: TransitionRecover}},
		{3, OutcomeBlocked, 2, false, Transition{Kind: TransitionEscalate}},
		{3, OutcomeBlocked, 2, true, Transition{Kind: TransitionRecover}},
	}
	for _, tc := range cases {
		got := PlanTransition(tc.stage, tc.outcome, tc.recoveries, tc.override)
		if got != tc.want {
			t.Fatalf("PlanTransition(%d, %q, %d, %v) = %+v, want %+v", tc.stage, tc.outcome, tc.recoveries, tc.override, got, tc.want)
		}
	}
}

func TestGuardrails_HandoffProblem(t *testing.T) {
	if got := HandoffProblem(0, OutcomeAdvance, false, true, false); !strings.Contains(got, "discovery") || got != ErrResearchNeedsDiscover {
		t.Fatalf("HandoffProblem(0, advance, false, true, false) = %q, want %q", got, ErrResearchNeedsDiscover)
	}
	if got := HandoffProblem(0, OutcomeDone, true, true, false); got != "" {
		t.Fatalf("HandoffProblem(0, done, true, true, false) = %q, want empty", got)
	}
	if got := HandoffProblem(0, OutcomeFast, true, false, false); got != "" {
		t.Fatalf("HandoffProblem(0, fast, true, false, false) = %q, want empty", got)
	}
	if got := HandoffProblem(0, OutcomeFast, false, true, false); !strings.Contains(got, "discovery") || got != ErrResearchNeedsDiscover {
		t.Fatalf("HandoffProblem(0, fast, false, true, false) = %q, want %q", got, ErrResearchNeedsDiscover)
	}
	for _, stage := range []int{StageDesign, StagePlan, StageExecute} {
		if got := HandoffProblem(stage, OutcomeFast, true, true, false); !strings.Contains(got, "Research") || got != ErrFastResearchOnly {
			t.Fatalf("HandoffProblem(%d, fast, true, true, false) = %q, want %q", stage, got, ErrFastResearchOnly)
		}
	}
	if got := HandoffProblem(1, OutcomeDone, true, true, false); !strings.Contains(got, "cannot end") || got != ErrMidStageCannotEnd {
		t.Fatalf("HandoffProblem(1, done, true, true, false) = %q, want %q", got, ErrMidStageCannotEnd)
	}
	if got := HandoffProblem(2, OutcomeDone, true, true, false); !strings.Contains(got, "cannot end") || got != ErrMidStageCannotEnd {
		t.Fatalf("HandoffProblem(2, done, true, true, false) = %q, want %q", got, ErrMidStageCannotEnd)
	}
	if got := HandoffProblem(3, OutcomeDone, true, false, false); !strings.Contains(got, "implement_worker") || got != ErrExecuteNeedsImplement {
		t.Fatalf("HandoffProblem(3, done, true, false, false) = %q, want %q", got, ErrExecuteNeedsImplement)
	}
	if got := HandoffProblem(3, OutcomeBlocked, true, false, false); got != "" {
		t.Fatalf("HandoffProblem(3, blocked, true, false, false) = %q, want empty", got)
	}
	if got := HandoffProblem(3, OutcomeDone, true, true, false); got != "" {
		t.Fatalf("HandoffProblem(3, done, true, true, false) = %q, want empty", got)
	}
	if got := HandoffProblem(0, OutcomeBlocked, false, false, false); got != ErrResearchNeedsDiscover {
		t.Fatalf("HandoffProblem(0, blocked, false, false, false) = %q, want %q", got, ErrResearchNeedsDiscover)
	}
	if got := HandoffProblem(0, OutcomeBlocked, false, false, true); got != "" {
		t.Fatalf("HandoffProblem(0, blocked, false, false, true) = %q, want empty", got)
	}
	if got := HandoffProblem(0, OutcomeAdvance, false, false, true); got != ErrResearchNeedsDiscover {
		t.Fatalf("HandoffProblem(0, advance, false, false, true) = %q, want %q", got, ErrResearchNeedsDiscover)
	}
	if got := HandoffProblem(0, OutcomeFast, false, false, true); got != ErrResearchNeedsDiscover {
		t.Fatalf("HandoffProblem(0, fast, false, false, true) = %q, want %q", got, ErrResearchNeedsDiscover)
	}
}

func TestGuardrails_FastProblem(t *testing.T) {
	tripped := State{Fast: true, FastTripped: true}
	stopped := fmt.Sprintf(ErrFastTrippedFmt, Stages[StageDesign].Label)
	cases := []struct {
		name    string
		stage   int
		outcome Outcome
		state   State
		want    string
	}{
		{"tripped", StageExecute, OutcomeDone, tripped, stopped},
		{"tripped research", StageResearch, OutcomeFast, tripped, ""},
		{"not tripped", StageExecute, OutcomeDone, State{Fast: true}, ""},
		{"not fast", StageExecute, OutcomeDone, State{FastTripped: true}, ""},
		{"no fast", StageResearch, OutcomeFast, State{NoFast: true}, ErrFastDisabled},
		{"fast allowed", StageResearch, OutcomeFast, State{}, ""},
		{"no fast ignored", StageResearch, OutcomeAdvance, State{NoFast: true}, ""},
	}
	for _, tc := range cases {
		if got := FastProblem(tc.stage, tc.outcome, tc.state, Stages[StageDesign].Label); got != tc.want {
			t.Errorf("%s: FastProblem(%d, %q, %+v) = %q, want %q", tc.name, tc.stage, tc.outcome, tc.state, got, tc.want)
		}
	}
}

func TestGuardrails_BindStageWorker(t *testing.T) {
	execMarker := spec.Marker{ID: "run-abc123", Stage: 3}
	explore := WorkerParams{Prompt: "Where is BindTask defined?", RunID: new("run-abc123")}
	if blk := BindStageWorker(execMarker, &explore); blk != nil {
		t.Fatalf("expected nil block for Execute exploration, got %+v", blk)
	}
	if explore.Stage != nil || explore.RunID != nil {
		t.Fatalf("expected Stage and RunID to be nil in Execute exploration, got Stage=%v RunID=%v", explore.Stage, explore.RunID)
	}

	if blk := BindStageWorker(execMarker, &WorkerParams{Prompt: "Review", ReviewPaths: []string{"retry.go"}}); blk == nil || !blk.Block || blk.Reason != ErrExecuteWorkerReview {
		t.Fatalf("expected Execute reviewPaths block, got %+v", blk)
	}
	for _, model := range []string{"antigravity/gemini-4-hydrogen-low", "antigravity/"} {
		if blk := BindStageWorker(execMarker, &WorkerParams{Prompt: "Audit", Model: new(model)}); blk == nil || !blk.Block || blk.Reason != ErrExecuteWorkerReview {
			t.Fatalf("Execute with the Antigravity key %q = %+v, want a review block", model, blk)
		}
	}
	for _, model := range []string{"zai/glm-5.3-flash", "gemini-4-hydrogen-low", "unknown-model"} {
		audit := WorkerParams{Prompt: "Audit", Model: new(model)}
		if blk := BindStageWorker(execMarker, &audit); blk != nil || audit.RunID != nil || audit.Model == nil || *audit.Model != model {
			t.Fatalf("Execute exploration with model %q = %+v, params %+v; want it to pass and keep the model", model, blk, audit)
		}
	}

	var emptyPaths WorkerParams
	if err := json.Unmarshal([]byte(`{"prompt":"Review","reviewPaths":[]}`), &emptyPaths); err != nil {
		t.Fatal(err)
	}
	if blk := BindStageWorker(execMarker, &emptyPaths); blk == nil || !blk.Block {
		t.Fatalf("expected empty reviewPaths array to block in Execute, got %+v", blk)
	}

	resMarker := spec.Marker{ID: "run-abc123", Stage: 0}
	bound := WorkerParams{Prompt: "Check PrepareQueue cleanup"}
	if blk := BindStageWorker(resMarker, &bound); blk != nil {
		t.Fatalf("expected Research discovery bind to succeed, got %+v", blk)
	}
	if bound.Stage == nil || *bound.Stage != "discover" || bound.RunID == nil || *bound.RunID != "run-abc123" {
		t.Fatalf("unexpected mutated params: %+v", bound)
	}
	raw, err := json.Marshal(bound)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"prompt":"Check PrepareQueue cleanup","stage":"discover","runId":"run-abc123"}`
	if string(raw) != wantJSON {
		t.Fatalf("marshaled bound = %s, want %s", raw, wantJSON)
	}

	wrongRun := bound
	wrongRun.RunID = new("run-def456")
	if blk := BindStageWorker(resMarker, &wrongRun); blk == nil || !blk.Block || blk.Reason != ErrWorkerResearchOnly {
		t.Fatalf("expected mismatched runId block, got %+v", blk)
	}

	wrongStage := bound
	wrongStage.Stage = new("review")
	if blk := BindStageWorker(resMarker, &wrongStage); blk == nil || !blk.Block || blk.Reason != ErrWorkerResearchOnly {
		t.Fatalf("expected review stage block in Research, got %+v", blk)
	}

	if blk := BindStageWorker(spec.Marker{ID: "run-abc123", Stage: 1}, &WorkerParams{Prompt: "Check source"}); blk == nil || !blk.Block || blk.Reason != ErrWorkerResearchOnly {
		t.Fatalf("expected Design stage block, got %+v", blk)
	}
}

func TestGuardrails_ShouldStartWorkflow(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"Refactor the scheduler to inject a clock and add deterministic tests.", true},
		{"i want you to check and see if there are any obvious bugs and issues that exists in this project", true},
		{"Could you audit this codebase for regressions?", true},
		{"Can you check whether the tests passed in this project?", false},
		{"What are some obvious bugs in this project?", false},
		{"How would you refactor the backup scheduler?", false},
		{"Fix this one-line typo in scheduler.go.", false},
		{"Now let's implement the chosen plan from earlier.", false},
		{"Now let’s implement the chosen plan from earlier.", false},
		{"Let’s refactor the scheduler across packages and verify tests.", true},
		{"yes go ahead and resolve", true},
		{"now i need you to resolve this issue: playback returns 403 from googlevideo", true},
		{"go ahead and push", false},
		{"resolve all risks", false},
		{"remove the unused import from main.go please", false},
		{"also fix it", false},
		{"then fix it", false},
		{"check the logs for errors", false},
		{"ok, fix it", false},
	}
	for _, tc := range cases {
		if got := ShouldStartWorkflowWith(tc.input, nil); got != tc.want {
			t.Fatalf("ShouldStartWorkflowWith(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestGuardrails_ShouldStartFollowUp(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"resolve all risks", true},
		{"yes go ahead and resolve the remaining issues", true},
		{"resolve all issues first ten push", true},
		{"now i need you to resolve this issue: 403 on /api", true},
		{"go ahead and push", false},
		{"ok, fix it", false},
		{"fix it", false},
		{"should we resolve all risks?", false},
		{"what are the remaining risks?", false},
		{"fix the typo in all docs", false},
		{"commit", false},
		{"continue", false},
	}
	for _, tc := range cases {
		if got := ShouldStartFollowUpWith(tc.input, nil); got != tc.want {
			t.Fatalf("ShouldStartFollowUpWith(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
	if got := ShouldStartWorkflowWith("resolve all risks", nil); got {
		t.Fatalf("the fresh path must not start on a short three-word follow-up")
	}
}

func TestIntentCorpus(t *testing.T) {
	cases := []struct {
		text       string
		label      string
		fresh      bool
		afterDone  bool
		routerOnly bool
	}{
		{text: "i want you to check this project for obvious bugs and maybe feature suggestions", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i want you to check and see if there are any obvious bugs and issues that exists in this project", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i want you to check and see if there are any bugs in this project that is subtle and leak", label: "substantial-new", fresh: true, afterDone: true},
		{text: "audit the repository for defects: logic bugs, race conditions, unhandled errors and leaks", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i want you to redesign the packaging and installation flow", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i want you to rewrite the worker runner", label: "substantial-new", fresh: true, afterDone: true},
		{text: "implement the router changes and add tests", label: "substantial-new", fresh: true, afterDone: true},
		{text: "refactor the engine and keep every test green", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i want you to nuke the existing subagents md and skills for pi", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i need a complete refactor of the project structure to the standard golang", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i want you to remove all the hardcoded models and make this configurable", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i want you to clean up all documentation in the project", label: "substantial-new", fresh: false, afterDone: true},
		{text: "i want you to remove all the \"hardcoded\" models and make this configurable", label: "substantial-new", fresh: true, afterDone: true},
		{text: "now i need you to do some research and think of the best way for us to maximize and make use of a decision-making model like Clef-flash for the most optimal token usage", label: "substantial-new", fresh: true, afterDone: true},
		{text: "after, i want you to completely clean up all documentations in the project. there's just simply too much text.", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i need a complete refactor of the project structure to the standard golang. i want you to deduplicate as much code as possible.", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i need you to check for bugs, race conditions, unhandled errors/contexts, leaks", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i want you to check and see if you can suggest any more features/fixes", label: "substantial-new", fresh: true, afterDone: true},
		{text: "check and look for bugs in the logic", label: "substantial-new", fresh: true, afterDone: true},
		{text: "make sure to clean up my .pi and clean up all the legacy artifacts", label: "substantial-new", fresh: true, afterDone: true},
		{text: "now, i want us to significantly improve the classifier. for example, it shouldn't use non-openweight models from opencode-go or ollama-cloud", label: "substantial-new", fresh: true, afterDone: true},
		{text: "now i want you to optimize the classifier further with all existing conversations i have with pi. with my prompts", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i need a streamlined packaging/installation process for this. right now, it only support pi coding agent", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "i need you to automatically parse latest csv livebench from the XHR in https://livebench.ai/#/", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "let's use go 1.27 for everything (latest). update all dependencies as well", label: "substantial-new", fresh: true, afterDone: true},
		{text: "let's remove pi-agy while you're at it as it seems to be useless now", label: "substantial-new", fresh: true, afterDone: true},
		{text: "did not finish last task. also, i want the classifier model to determine what best value model to use for the reviewer as well.", label: "substantial-new", fresh: true, afterDone: true},
		{text: "another thing to consider, i have opencode-go subscription as well. we need to load balance based on token quota availability. glm has the most, ollama-cloud second, opencode-go last.", label: "substantial-new", fresh: true, afterDone: true},
		{text: "Can you wire up OpenTelemetry tracing through all the services?", label: "substantial-new", fresh: true, afterDone: true},
		{text: "port the cli to go", label: "substantial-new", fresh: true, afterDone: true},
		{text: "make sure we gitignore irrelevant stuff to our repository. clean up our repository. clean up legacy artifacts", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "now can we make sure the \"subagents\" make use of the existing skills as much as possible? maybe even implement making use of classifier to identify which available skills can possibly help based on the prompt", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "i want us to do a cutover for our local pi config", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i also need model/s dedicated for compacting. we should create/add a pi extension that would ensure that that specific model compacts the context", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "i want us to load balance based on token quota availability", label: "substantial-new", fresh: true, afterDone: true},
		{text: "considering our current architecture is there still a point in using a good model as the orchestrator", label: "question", fresh: false, afterDone: false},
		{text: "i want you to make sure this works even if the primary model is not claude", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "i want us to follow this paper: https://arxiv.org/abs/2603.16021", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "resolve all risks", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "resolve risks", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "now make sure to fix the test and ensure no race conditions, unhandled context, unhandled errors, memory leaks, goroutine leaks, etc.", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "i want you to fix the issue of models producing output exceeding the limit", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "now, let's implement", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "resolve all remaining risks", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "i want you to resolve the remaining risks", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "let's resolve the risks especially the 2nd one", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "let's resolve all the issues", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "resolve all issues first ten push", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "yes go ahead and resolve the remaining issues", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "now i need you to resolve this issue: 403 on /api", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "go ahead and resolve all that", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "go ahead and resolve all bugs", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "yes go ahead and resolve", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "let's make sure we resolve that gap", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "make sure to resolve the gaps. add tests to avoid regression", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "make sure we resolve the windows test issue", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "now, i want you to fix the premature timeout issue", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "let's resolve all the risks. also, make sure ollama-cloud is in the listing of candidates", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "please resolve the remaining risks", label: "substantial-followup", fresh: true, afterDone: true},
		{text: "let's fix all the failing tests", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "fix all the review comments", label: "substantial-followup", fresh: false, afterDone: true},
		{text: "fix the typo in all docs", label: "small-fix", fresh: false, afterDone: false},
		{text: "remove all", label: "small-fix", fresh: false, afterDone: false},
		{text: "Change the default port to 8081.", label: "small-fix", fresh: false, afterDone: false},
		{text: "remove all the debug prints", label: "small-fix", fresh: false, afterDone: false},
		{text: "completely remove the unused import", label: "small-fix", fresh: false, afterDone: false},
		{text: "remove the unused import as it is unused", label: "small-fix", fresh: false, afterDone: false},
		{text: "i want the output to be shorter", label: "small-fix", fresh: false, afterDone: false},
		{text: "please follow the proper workflow when resolving these issues", label: "small-fix", fresh: false, afterDone: false},
		{text: "improve the error message", label: "small-fix", fresh: false, afterDone: false},
		{text: "fix the error message", label: "small-fix", fresh: false, afterDone: false},
		{text: "please remove the whole comment block in main.go", label: "small-fix", fresh: false, afterDone: false},
		{text: "remove the entire file foo.go", label: "small-fix", fresh: false, afterDone: false},
		{text: "done", label: "small-fix", fresh: false, afterDone: false},
		{text: "cd", label: "small-fix", fresh: false, afterDone: false},
		{text: "installed ffmpeg", label: "small-fix", fresh: false, afterDone: false},
		{text: "continue", label: "small-fix", fresh: false, afterDone: false},
		{text: "i just reloaded", label: "small-fix", fresh: false, afterDone: false},
		{text: "let's undo the force", label: "small-fix", fresh: false, afterDone: false},
		{text: "force use z.ai instead", label: "config-steer", fresh: false, afterDone: false},
		{text: "try it again", label: "small-fix", fresh: false, afterDone: false},
		{text: "just commit the code you don't own for this if you think it is appropriate", label: "git-release", fresh: false, afterDone: false},
		{text: "please update my configs so i can try it myself", label: "config-steer", fresh: false, afterDone: false},
		{text: "make sure to deploy the fix", label: "git-release", fresh: false, afterDone: false},
		{text: "the workflow method, where does it write the tree?", label: "question", fresh: false, afterDone: false},
		{text: "can we just always have it like that? no need to opt-in?", label: "question", fresh: false, afterDone: false},
		{text: "does it actually follow the idea of the paper?", label: "question", fresh: false, afterDone: false},
		{text: "is gemma4 the best option for this?", label: "question", fresh: false, afterDone: false},
		{text: "did you push this already to remote repo?", label: "question", fresh: false, afterDone: false},
		{text: "did you put in my configs the cloudflare stuff already?", label: "question", fresh: false, afterDone: false},
		{text: "what do i need to run for you to have libraries", label: "question", fresh: false, afterDone: false},
		{text: "why did you just use kimi-k3.1-pro for research? optimize the logic behind this", label: "substantial-new", fresh: true, afterDone: true},
		{text: "i was told there was a queued-task resource leak in PrepareQueue error path. is that also true?", label: "question", fresh: false, afterDone: false},
		{text: "can you check and see if you're able to resolve it?", label: "question", fresh: false, afterDone: false},
		{text: "what are the remaining risks?", label: "question", fresh: false, afterDone: false},
		{text: "should we resolve all risks?", label: "question", fresh: false, afterDone: false},
		{text: "how would you refactor the backup scheduler?", label: "question", fresh: false, afterDone: false},
		{text: "why did my model selection change to another model?", label: "question", fresh: false, afterDone: false},
		{text: "go ahead and push", label: "git-release", fresh: false, afterDone: false},
		{text: "go ahead", label: "approval-chat", fresh: false, afterDone: false},
		{text: "go", label: "approval-chat", fresh: false, afterDone: false},
		{text: "push repo", label: "git-release", fresh: false, afterDone: false},
		{text: "push to the repo and create a PR without description", label: "git-release", fresh: false, afterDone: false},
		{text: "i do prefer option 1. let's do implementation of a plugin adapter", label: "approval-chat", fresh: false, afterDone: false},
		{text: "let's continue with the implementation", label: "approval-chat", fresh: false, afterDone: false},
		{text: "ok, fix it", label: "approval-chat", fresh: false, afterDone: false},
		{text: "yes", label: "approval-chat", fresh: false, afterDone: false},
		{text: "perfect, ship it", label: "approval-chat", fresh: false, afterDone: false},
		{text: "commit", label: "git-release", fresh: false, afterDone: false},
		{text: "go ahead and do complete cutover", label: "approval-chat", fresh: false, afterDone: false},
		{text: "I pay for AI pro. that sounds good. let's do that", label: "approval-chat", fresh: false, afterDone: false},
		{text: "but i want the implementers to be decided by clef", label: "approval-chat", fresh: false, afterDone: false},
		{text: "btw, i'm not just referring to scouts but also implementers", label: "approval-chat", fresh: false, afterDone: false},
		{text: "my bad. z.ai should be available now", label: "approval-chat", fresh: false, afterDone: false},
		{text: "go ahead and commit", label: "git-release", fresh: false, afterDone: false},
		{text: "try using antigravity for the worker this time", label: "config-steer", fresh: false, afterDone: false},
		{text: "make sure to adjust github workflows accordingly", label: "small-fix", fresh: false, afterDone: false},
		{text: "also fix the plan mode stuff. i'll let you decide which is better", label: "small-fix", fresh: false, afterDone: false},
		{text: "taking too long", label: "small-fix", fresh: false, afterDone: false},
		{text: "still taking too long", label: "small-fix", fresh: false, afterDone: false},
		{text: "test", label: "small-fix", fresh: false, afterDone: false},
		{text: "consider qwen4 as well", label: "config-steer", fresh: false, afterDone: false},
		{text: "~/.clef-id has account id", label: "small-fix", fresh: false, afterDone: false},
		{text: "now, i want to override workers to use deepseek v4.1 exclusively in my config temporarily", label: "config-steer", fresh: false, afterDone: false},
		{text: "now make sure we're using the latest version of this in our own machine", label: "small-fix", fresh: false, afterDone: false},
		{text: "let's deploy it to our own so i can test it", label: "git-release", fresh: false, afterDone: false},
		{text: "how about now, is that what is supposed to happen? also, why the need for /workflow-next?", label: "question", fresh: false, afterDone: false},
		{text: "now, where is agy getting used? i mean antigravity with its models?", label: "question", fresh: false, afterDone: false},
		{text: "actually, considering this paper: https://arxiv.org/html/2603.16021v1 would having subagents be against the philosophy?", label: "question", fresh: false, afterDone: false},
		{text: "just now, it chose zai/glm-4.7 as a implementer when it's not even in livebench anymore due to how old it is. how did it even get here", label: "question", fresh: false, afterDone: false},
		{text: "uhm why did you just use kimi-k3.1-pro for research? optimize the logic behind this. kimi is known to be pretty expensive", label: "substantial-new", fresh: true, afterDone: true},
		{text: "can you check for bugs in this?", label: "question", fresh: false, afterDone: false},
		{text: "did you check for leaks in the runner?", label: "question", fresh: false, afterDone: false},
		{text: "push to github repo and create a PR without description and wait for CI to go green", label: "git-release", fresh: false, afterDone: false},
		{text: "push it", label: "git-release", fresh: false, afterDone: false},
		{text: "commit and push the changes", label: "git-release", fresh: false, afterDone: false},
		{text: "cut a release and tag main", label: "git-release", fresh: false, afterDone: false},
		{text: "merge this into main and publish", label: "git-release", fresh: false, afterDone: false},
		{text: "open a pr for this branch", label: "git-release", fresh: false, afterDone: false},
		{text: "switch provider to z.ai", label: "config-steer", fresh: false, afterDone: false},
		{text: "use kimi this time", label: "config-steer", fresh: false, afterDone: false},
		{text: "set the decider to clef-flash", label: "config-steer", fresh: false, afterDone: false},
		{text: "change the router thinking effort to high", label: "config-steer", fresh: false, afterDone: false},
		{text: "switch the default model to gemini", label: "config-steer", fresh: false, afterDone: false},
		{text: "use the default model for the plan stage", label: "config-steer", fresh: false, afterDone: false},
		{text: "pause", label: "workflow-control", fresh: false, afterDone: false},
		{text: "pause the workflow", label: "workflow-control", fresh: false, afterDone: false},
		{text: "now, pause the workflow after this stage", label: "workflow-control", fresh: false, afterDone: false},
		{text: "stop the run", label: "workflow-control", fresh: false, afterDone: false},
		{text: "resume", label: "workflow-control", fresh: false, afterDone: false},
		{text: "continue the workflow", label: "workflow-control", fresh: false, afterDone: false},
		{text: "abort the run", label: "workflow-control", fresh: false, afterDone: false},
		{text: "skip to execute", label: "workflow-control", fresh: false, afterDone: false},
		{text: "skip ahead to plan", label: "workflow-control", fresh: false, afterDone: false},
		{text: "jump to design", label: "workflow-control", fresh: false, afterDone: false},
		{text: "go back to design and pick a different approach", label: "workflow-control", fresh: false, afterDone: false},
		{text: "redo the plan", label: "workflow-control", fresh: false, afterDone: false},
		{text: "rerun the research stage", label: "workflow-control", fresh: false, afterDone: false},
		{text: "migrate the deploy pipeline to k8s across all services", label: "substantial-new", fresh: true, afterDone: true},
		{text: "commit after each fix and refactor the router across all packages", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "use glm this time and implement the retry queue", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "switch the provider abstraction to an interface across all clients", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "thanks", label: "approval-chat", fresh: false, afterDone: false},
		{text: "now, without interrupting current sessions, i want us to \"compile\" this entire workflow into one binary, if that makes sense?", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "refactor the session store across all packages, okay?", label: "substantial-new", fresh: true, afterDone: true},
		{text: "is that okay?", label: "question", fresh: false, afterDone: false},
		{text: "merge all the config loaders into one package", label: "substantial-new", fresh: false, afterDone: false, routerOnly: true},
		{text: "merge all to main", label: "git-release", fresh: false, afterDone: false},
		{text: "commit all and push", label: "git-release", fresh: false, afterDone: false},
		{text: "use kimi-k3.1-pro this time", label: "config-steer", fresh: false, afterDone: false},
		{text: "switch to gemma4", label: "config-steer", fresh: false, afterDone: false},
		{text: "try using minimax-m2.5 this time", label: "config-steer", fresh: false, afterDone: false},
		{text: "please pause the workflow after this stage", label: "workflow-control", fresh: false, afterDone: false},
		{text: "ok, stop the run", label: "workflow-control", fresh: false, afterDone: false},
		{text: "skip ahead to execute", label: "workflow-control", fresh: false, afterDone: false},
		{text: "go back to the previous stage", label: "workflow-control", fresh: false, afterDone: false},
		{text: "redo the design stage", label: "workflow-control", fresh: false, afterDone: false},
		{text: "alright, resume", label: "workflow-control", fresh: false, afterDone: false},
		{text: "abort the run, the approach is wrong", label: "workflow-control", fresh: false, afterDone: false},
	}
	for _, tc := range cases {
		fresh := ShouldStartWorkflowWith(tc.text, nil)
		follow := ShouldStartFollowUpWith(tc.text, nil)
		if fresh != tc.fresh {
			t.Fatalf("ShouldStartWorkflowWith(%q) = %v, want %v", tc.text, fresh, tc.fresh)
		}
		if (fresh || follow) != tc.afterDone {
			t.Fatalf("after a done run %q = %v, want %v", tc.text, fresh || follow, tc.afterDone)
		}
		switch tc.label {
		case "question", "approval-chat", "small-fix":
			if fresh || follow {
				t.Fatalf("%q is %s and must not start a run", tc.text, tc.label)
			}
		case "git-release", "config-steer", "workflow-control":
			if fresh || follow {
				t.Fatalf("%q is %s and must not start a run", tc.text, tc.label)
			}
			if !NeverStarts(tc.text) {
				t.Fatalf("%q is %s but NeverStarts is false", tc.text, tc.label)
			}
		case "substantial-followup":
			if !follow {
				t.Fatalf("%q is a substantial follow-up but does not start a run", tc.text)
			}
		case "substantial-new":
			if tc.routerOnly == (fresh || follow) {
				t.Fatalf("%q routerOnly = %v with fresh/follow = %v/%v", tc.text, tc.routerOnly, fresh, follow)
			}
		default:
			t.Fatalf("unknown label %q for %q", tc.label, tc.text)
		}
	}
}

func TestHandoffByteCap(t *testing.T) {
	if HandoffBytes != 16384 {
		t.Fatalf("HandoffBytes = %d, want 16384", HandoffBytes)
	}
}

func TestStatusAndNudgeTexts(t *testing.T) {
	if got := StatusStage("run-abc123", StageResearch); got != "Endmin run-abc123: Research" {
		t.Fatalf("StatusStage = %q", got)
	}
	if got := StatusPausing("run-abc123", StageDesign); got != "Endmin run-abc123: Design (pausing)" {
		t.Fatalf("StatusPausing = %q", got)
	}
	if got := StatusPausedAfter("run-abc123", StagePlan); got != "Endmin run-abc123: paused after Plan" {
		t.Fatalf("StatusPausedAfter = %q", got)
	}
	if got := StatusComplete("run-abc123"); got != "Endmin run-abc123: complete" {
		t.Fatalf("StatusComplete = %q", got)
	}
	if got := StatusEscalated("run-abc123"); got != "Endmin run-abc123: needs operator guidance" {
		t.Fatalf("StatusEscalated = %q", got)
	}
	if got := StatusClosed("run-abc123"); got != "Endmin run-abc123: closed; chat freely" {
		t.Fatalf("StatusClosed = %q", got)
	}
	wantEnded := "Endmin Execute ended without a handoff. Add guidance with /workflow-override, then ask it to continue."
	if got := EndedWithoutHandoffText(StageExecute); got != wantEnded {
		t.Fatalf("EndedWithoutHandoffText = %q, want %q", got, wantEnded)
	}
}

func TestBindStageWorkerKeepsAnExplicitModelThroughResearch(t *testing.T) {
	resMarker := spec.Marker{ID: "run-abc123", Stage: 0}
	for _, model := range []string{"zai/glm-5.3-flash", "gemini-4-hydrogen-low"} {
		bound := WorkerParams{Prompt: "Check source", Model: new(model)}
		if blk := BindStageWorker(resMarker, &bound); blk != nil {
			t.Fatalf("expected Research discovery bind to succeed for %q, got %+v", model, blk)
		}
		raw, err := json.Marshal(bound)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"prompt":"Check source","model":"` + model + `","stage":"discover","runId":"run-abc123"}`; string(raw) != want {
			t.Fatalf("marshaled bound = %s, want %s", raw, want)
		}
	}
	if blk := BindStageWorker(resMarker, &WorkerParams{Prompt: "Check source", Stage: new("review"), Model: new("gemini-4-hydrogen-low")}); blk == nil || !blk.Block || blk.Reason != ErrWorkerResearchOnly {
		t.Fatalf("a review stage stays blocked in Research whatever the model: %+v", blk)
	}
}

func TestGuardrails_IsQuestion(t *testing.T) {
	for _, input := range []string{"how would you refactor the backup scheduler?", "  is this done?  ", "\nreally?\n", "?", "how would you refactor the backup scheduler", "what do i need to run for you to have libraries", "considering our current architecture is there still a point in using a good model", "can you explain how the router works?", "how does the decider pick a stage", "what does NeverStarts do"} {
		if !IsQuestion(input) {
			t.Errorf("IsQuestion(%q) = false, want true", input)
		}
	}
	for _, input := range []string{"what? now", "done", "? maybe", "", "can you check why the build fails", "could you fix the scheduler", "can you wire up opentelemetry tracing through all the services?", "why did you use kimi? optimize the logic instead", "should be fine, implement the cache", "how about we refactor the router across all packages", "when the decider vetoes, fall back to the regex", "why is this slow, optimize it across all packages", "there should be no dialog for the operator anymore at each stage okay?", "rewrite the scheduler so it never blocks, if that makes sense?"} {
		if IsQuestion(input) {
			t.Errorf("IsQuestion(%q) = true, want false", input)
		}
	}
}

func TestIsSteer(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"please follow the proper workflow when resolving these issues", true},
		{"follow the plan", true},
		{"stick to our process", true},
		{"i want us to follow this paper: https://x", false},
		{"fix the scheduler", false},
		{"follow up on the failing tests later?", false},
		{"force use z.ai instead", true},
		{"switch provider to z.ai", true},
		{"use kimi this time", true},
		{"use the default model for the plan stage", true},
		{"now, i want to override workers to use deepseek v4.1 exclusively in my config temporarily", true},
		{"try using antigravity for worker this time", true},
		{"consider qwen4 as well", true},
		{"update my configs", true},
		{"please update my configs so i can try it myself", true},
		{"use glm this time and implement the retry queue", false},
		{"switch the provider abstraction to an interface across all clients", false},
		{"considering our current architecture is there still a point in using a good model", false},
		{"use go 1.27 for everything and update all dependencies", false},
		{"continue", false},
		{"use errors.Is instead of == in the store", false},
		{"switch to non-blocking sockets in the server", false},
		{"change the router so jumps respect pause", false},
		{"switch the decider to clef", true},
		{"use opencode-go/deepseek-v4.1-flash", true},
	}
	for _, tc := range cases {
		if got := IsSteer(tc.input); got != tc.want {
			t.Fatalf("IsSteer(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestIsGitAction(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"push it", true},
		{"push repo", true},
		{"go ahead and push", true},
		{"commit", true},
		{"commit and push the changes", true},
		{"just commit the code you don't own for this if you think it is appropriate", true},
		{"make sure to deploy the fix", true},
		{"let's deploy it to our own so i can test it", true},
		{"open a pr for this branch", true},
		{"cut a release and tag main", true},
		{"merge this into main and publish", true},
		{"ship it", true},
		{"push to github repo and create a PR without description and wait for CI to go green", true},
		{"resolve all issues first ten push", false},
		{"i want you to resolve the remaining risks. then make sure to push all changes afterwards and create a gh pr", false},
		{"migrate the deploy pipeline to k8s across all services", false},
		{"commit after each fix and refactor the router across all packages", false},
		{"the deploy pipeline is broken", false},
		{"deployments are failing", false},
		{"did you push this already to remote repo?", false},
		{"push", true},
		{"commit the changes", true},
		{"push to origin", true},
		{"merge it into main", true},
		{"tag v1.2.0 and push", true},
		{"cut a release", true},
		{"open a PR for this", true},
		{"deploy it to prod", true},
		{"just commit", true},
		{"merge the two config loaders into one", false},
		{"merge all the config loaders", false},
		{"merge all", true},
		{"push all of it", true},
		{"commit all the changes", true},
		{"release the lock before calling flush", false},
		{"push the validation down into the parser", false},
		{"tag each span with the run id", false},
		{"deploy the new handler behind a feature flag", false},
		{"Add a retry queue to the uploader with backoff. Then commit and push.", false},
		{"Wire the new cache into the session store. After that push it.", false},
		{"looks good. push it", true},
		{"ok, commit and push the changes", true},
	}
	for _, tc := range cases {
		if got := IsGitAction(tc.input); got != tc.want {
			t.Fatalf("IsGitAction(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestIsWorkflowControl(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"pause", true},
		{"pause the workflow", true},
		{"pause after this stage", true},
		{"now, pause the workflow after this stage", true},
		{"stop the workflow", true},
		{"stop the run", true},
		{"resume", true},
		{"continue the workflow", true},
		{"abort the run", true},
		{"skip to execute", true},
		{"skip ahead to plan", true},
		{"jump to design", true},
		{"go back to design and pick a different approach", true},
		{"redo the plan", true},
		{"rerun the research stage", true},
		{"continue", false},
		{"let's continue with the implementation", false},
		{"the plan looks good", false},
		{"stop wasting tokens on this task", false},
	}
	for _, tc := range cases {
		if got := IsWorkflowControl(tc.input); got != tc.want {
			t.Fatalf("IsWorkflowControl(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestNeverStarts(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"push it", true},
		{"use kimi this time", true},
		{"pause the workflow", true},
		{"redo the plan", true},
		{"switch provider to z.ai", true},
		{"what are the remaining risks?", true},
		{"why did you use kimi for research", true},
		{"migrate the deploy pipeline to k8s across all services", false},
		{"commit after each fix and refactor the router across all packages", false},
		{"use glm this time and implement the retry queue", false},
		{"switch the provider abstraction to an interface across all clients", false},
		{"can you check why the build fails", false},
		{"continue", false},
		{"implement the router changes and add tests", false},
	}
	for _, tc := range cases {
		if got := NeverStarts(tc.input); got != tc.want {
			t.Fatalf("NeverStarts(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestGuardrails_IsVague(t *testing.T) {
	vague := []string{
		"it",
		"that",
		"them",
		"those",
		"what we discussed",
		"the plan",
		"our chosen design",
		"the previous proposal",
		"our fix",
		"the agreed option",
		"it now",
		"that please",
		"the plan from earlier",
		"our design as planned",
		"  the\n  plan   ",
	}
	for _, input := range vague {
		if !IsVague(input) {
			t.Errorf("IsVague(%q) = false, want true", input)
		}
	}
	clear := []string{
		"",
		"the scheduler",
		"the plan for the retry loop",
		"implement the plan",
		"that scheduler drops tasks",
		"those tests",
		"it failed again, rewrite it",
		"the plan, then refactor the scheduler across packages and verify tests",
	}
	for _, input := range clear {
		if IsVague(input) {
			t.Errorf("IsVague(%q) = true, want false", input)
		}
	}
}

var embedded = []string{
	"prompts/endmin.md",
	"workflows/endmin/CONTEXT.md",
	"workflows/endmin/stages/01_research/CONTEXT.md",
	"workflows/endmin/stages/02_design/CONTEXT.md",
	"workflows/endmin/stages/03_plan/CONTEXT.md",
	"workflows/endmin/stages/04_execute/CONTEXT.md",
	"workflows/endmin/workers/discover.md",
	"workflows/endmin/workers/review.md",
}

func TestFilesEmbedsTheContractsAndTheSystemPrompt(t *testing.T) {
	var got []string
	err := fs.WalkDir(AssetFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		got = append(got, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, embedded) {
		t.Fatalf("embedded files = %s, want %s", strings.Join(got, " "), strings.Join(embedded, " "))
	}
	for _, path := range embedded {
		info, err := fs.Stat(AssetFiles(), path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Errorf("fs.Stat(Files(), %q) = %+v, %v, want a non-empty regular file", path, info, err)
		}
	}
	for _, path := range []string{"adapters", "workflows/endmin/runs", "adapters/pi"} {
		if _, err := fs.Stat(AssetFS, path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("fs.Stat(FS, %q) = %v, want %v", path, err, fs.ErrNotExist)
		}
	}
}

func embeddedContracts(t *testing.T) map[string][]byte {
	t.Helper()
	root := contractsRoot + "/workers"
	out := make(map[string][]byte)
	err := fs.WalkDir(AssetFiles(), root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(AssetFiles(), path)
		if readErr != nil {
			return readErr
		}
		out[strings.TrimPrefix(path, contractsRoot+"/")] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded contracts: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no embedded worker contracts found")
	}
	return out
}

func TestOpenSeedsWorkerContracts(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open err = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close err = %v", err)
		}
	})

	for rel, want := range embeddedContracts(t) {
		got, err := store.FS.ReadFile(rel)
		if err != nil {
			t.Fatalf("ReadFile(%q) err = %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("ReadFile(%q) = %q, want the embedded bytes", rel, got)
		}
	}
}

func TestOpenKeepsExistingAndRestoresMissingContracts(t *testing.T) {
	contracts := embeddedContracts(t)
	keys := make([]string, 0, len(contracts))
	for rel := range contracts {
		keys = append(keys, rel)
	}
	slices.Sort(keys)
	kept := keys[0]
	var restored string
	if len(keys) > 1 {
		restored = keys[1]
	}

	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("Open err = %v", err)
	}
	if err := store.FS.WriteFile(kept, []byte("custom"), 0o644); err != nil {
		t.Fatalf("WriteFile(%q) err = %v", kept, err)
	}
	if restored != "" {
		if err := store.FS.Remove(restored); err != nil {
			t.Fatalf("Remove(%q) err = %v", restored, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close err = %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen err = %v", err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("Close err = %v", err)
		}
	})

	got, err := reopened.FS.ReadFile(kept)
	if err != nil {
		t.Fatalf("ReadFile(%q) err = %v", kept, err)
	}
	if string(got) != "custom" {
		t.Fatalf("ReadFile(%q) = %q, want the custom bytes to survive", kept, got)
	}
	if restored == "" {
		t.Skip("only one embedded contract; nothing to restore")
	}
	got, err = reopened.FS.ReadFile(restored)
	if err != nil {
		t.Fatalf("ReadFile(%q) err = %v", restored, err)
	}
	if !bytes.Equal(got, contracts[restored]) {
		t.Fatalf("ReadFile(%q) = %q, want the embedded bytes to be restored", restored, got)
	}
}

func TestNextStepInResearchWithoutDiscoverWorker(t *testing.T) {
	got := NextStep("grep_search", StageResearch, []string{"read", "ls"})
	if got != NextResearchOutside {
		t.Fatalf("research next step = %q, want %q", got, NextResearchOutside)
	}
	if got == NextResearchHandoff {
		t.Fatalf("research next step %q points at the research handoff", got)
	}
	withWorker := NextStep("grep_search", StageResearch, []string{"read", "discover_worker"})
	if withWorker != NextDiscover {
		t.Fatalf("research next step with discover_worker = %q, want %q", withWorker, NextDiscover)
	}
	design := NextStep("grep_search", StageDesign, []string{"read"})
	if design != NextResearchHandoff {
		t.Fatalf("design next step = %q, want %q", design, NextResearchHandoff)
	}
}

// TestIndexRegexFileStripsCRLF pins Windows line-ending handling in the regex
// indexer: every declaration pattern is anchored at `^`, and a trailing `\r`
// would not stop the match but would leak into the recorded line text, so the
// parsed declaration must be identical to the LF version of the same file.
func TestIndexRegexFileStripsCRLF(t *testing.T) {
	lf := "message Foo {\n  string name = 1;\n}\n"
	crlf := "message Foo {\r\n  string name = 1;\r\n}\r\n"
	want := indexRegexFile("a.proto", []byte(lf))
	if len(want) != 1 {
		t.Fatalf("decls = %+v, want one", want)
	}
	got := indexRegexFile("a.proto", []byte(crlf))
	if !slices.Equal(got, want) {
		t.Fatalf("CRLF decls = %+v, want %+v", got, want)
	}
	if len(got) != 0 && got[0].Line != want[0].Line {
		t.Fatalf("line = %d, want %d", got[0].Line, want[0].Line)
	}
}

func TestFastPressureSignals(t *testing.T) {
	limits := spec.FastBreaker{YellowTokens: 32000, RedTokens: 64000, YellowTurns: 12, RedTurns: 24, SpendBudget: 1000}
	cases := []struct {
		name   string
		st     State
		window int64
		level  FastLevel
		reason string
	}{
		{"none", State{FastTokens: 100, FastTurns: 1, FastContext: 1000}, 0, FastNone, ""},
		{"context yellow", State{FastContext: 32000}, 0, FastYellow, "context reached 32000 tokens, the 32000-token yellow limit"},
		{"context red", State{FastContext: 64000}, 0, FastRed, "context reached 64000 tokens, the 64000-token red limit"},
		{"turns yellow", State{FastTurns: 12}, 0, FastYellow, "12 tool turns, the 12-turn yellow limit"},
		{"turns red", State{FastTurns: 24}, 0, FastRed, "24 tool turns, the 24-turn red limit"},
		{"spend yellow", State{FastTokens: 500}, 0, FastYellow, "500 tokens spent, half of the 1000-token budget"},
		{"spend red", State{FastTokens: 1000}, 0, FastRed, "1000 tokens spent, the 1000-token budget"},
		{"window yellow", State{FastContext: 16000}, 32000, FastYellow, "context reached 16000 tokens, the 16000-token yellow limit"},
		{"window red", State{FastContext: 25600}, 32000, FastRed, "context reached 25600 tokens, the 25600-token red limit"},
		{"widest window wins", State{FastContext: 25600}, 100000, FastNone, ""},
		{"highest signal wins", State{FastContext: 32000, FastTurns: 24}, 0, FastRed, "24 tool turns, the 24-turn red limit"},
	}
	for _, tc := range cases {
		level, reason := FastPressure(tc.st, limits, tc.window)
		if level != tc.level || reason != tc.reason {
			t.Errorf("%s: FastPressure = %v %q, want %v %q", tc.name, level, reason, tc.level, tc.reason)
		}
	}
}

func TestFastPressureIgnoresDisabledSignals(t *testing.T) {
	level, reason := FastPressure(State{FastContext: 1, FastTurns: 1, FastTokens: 1}, spec.FastBreaker{}, 0)
	if level != FastNone || reason != "" {
		t.Fatalf("zero limits = %v %q, want none", level, reason)
	}
	if got := FastRed.String(); got != "red" {
		t.Fatalf("FastRed.String() = %q", got)
	}
	if got := FastYellow.String(); !strings.Contains(got, "yellow") {
		t.Fatalf("FastYellow.String() = %q", got)
	}
}

func fastTunedBase() spec.FastBreaker {
	base := (spec.ModelConfig{}).FastBreakerConfig()
	base.AutoTune = true
	return base
}

func fastCompleteHistory(peaks []int64, turns []int) []FastHistoryEntry {
	entries := make([]FastHistoryEntry, 0, len(peaks))
	for i := range peaks {
		entries = append(entries, FastHistoryEntry{Run: fmt.Sprintf("run-%02d", i), Outcome: FastOutcomeComplete, PeakContext: peaks[i], Turns: turns[i]})
	}
	return entries
}

func fastFlatHistory(count int, peak int64, turns int) []FastHistoryEntry {
	peaks := make([]int64, count)
	turnsOut := make([]int, count)
	for i := range peaks {
		peaks[i] = peak
		turnsOut[i] = turns
	}
	return fastCompleteHistory(peaks, turnsOut)
}

func TestTuneFastBreakerNeedsSamplesAndAutoTune(t *testing.T) {
	base := fastTunedBase()
	base.AutoTune = false
	if got, samples := TuneFastBreaker(base, spec.FastBreaker{}, fastFlatHistory(20, 40000, 20)); got != base || samples != 0 {
		t.Fatalf("auto-tune off = %+v (%d samples), want the base config", got, samples)
	}
	base.AutoTune = true
	if got, samples := TuneFastBreaker(base, spec.FastBreaker{}, fastFlatHistory(fastTuneSamples-1, 40000, 20)); got != base || samples != 0 {
		t.Fatalf("nine samples = %+v (%d samples), want the base config", got, samples)
	}
	entries := append(fastFlatHistory(fastTuneSamples-1, 40000, 20), FastHistoryEntry{Outcome: FastOutcomeTripped, PeakContext: 90000, Turns: 40})
	if got, samples := TuneFastBreaker(base, spec.FastBreaker{}, entries); got != base || samples != 0 {
		t.Fatalf("trips must not count as samples: %+v (%d samples)", got, samples)
	}
}

func TestTuneFastBreakerDerivesThresholds(t *testing.T) {
	base := fastTunedBase()
	cases := []struct {
		name   string
		peak   int64
		turns  int
		yellow int
		red    int
		yturns int
		rturns int
	}{
		{"p90 in range", 40000, 20, 44000, 88000, 22, 44},
		{"clamped high", 1000000, 1000, 64000, 128000, 24, 48},
		{"clamped low", 100, 1, 16000, 32000, 6, 12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, samples := TuneFastBreaker(base, spec.FastBreaker{}, fastFlatHistory(10, tc.peak, tc.turns))
			if samples != 10 {
				t.Fatalf("samples = %d, want 10", samples)
			}
			if got.YellowTokens != tc.yellow || got.RedTokens != tc.red || got.YellowTurns != tc.yturns || got.RedTurns != tc.rturns {
				t.Fatalf("tuned = %+v, want yellow %d red %d turns %d/%d", got, tc.yellow, tc.red, tc.yturns, tc.rturns)
			}
			if got.SpendBudget != int64(got.YellowTokens)*int64(got.RedTurns) {
				t.Fatalf("spend budget = %d, want the derived value", got.SpendBudget)
			}
			if got.RedTokens < got.YellowTokens || got.RedTurns <= got.YellowTurns {
				t.Fatalf("tuned limits violate red > yellow: %+v", got)
			}
		})
	}
}

func TestTuneFastBreakerPercentileUsesSortedPeaks(t *testing.T) {
	base := fastTunedBase()
	peaks := []int64{10000, 20000, 30000, 40000, 40000, 40000, 40000, 40000, 40000, 200000}
	turns := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 20}
	got, _ := TuneFastBreaker(base, spec.FastBreaker{}, fastCompleteHistory(peaks, turns))
	if got.YellowTokens != 44000 {
		t.Fatalf("yellow tokens = %d, want the p90 peak (40000) with margin", got.YellowTokens)
	}
	if got.YellowTurns != 10 {
		t.Fatalf("yellow turns = %d, want the p90 turn count (9) with margin", got.YellowTurns)
	}
}

func TestTuneFastBreakerKeepsExplicitValues(t *testing.T) {
	cfg := spec.ModelConfig{FastBreaker: &spec.FastBreaker{
		AutoTune:     true,
		YellowTokens: 20000,
		RedTurns:     30,
	}}
	base := cfg.FastBreakerConfig()
	got, samples := TuneFastBreaker(base, cfg.FastBreakerOverrides(), fastFlatHistory(10, 40000, 20))
	if samples != 10 {
		t.Fatalf("samples = %d, want 10", samples)
	}
	if got.YellowTokens != 20000 || got.RedTurns != 30 {
		t.Fatalf("tuned = %+v, want the explicit 20000 tokens and 30 red turns", got)
	}
	if got.RedTokens != 40000 {
		t.Fatalf("red tokens = %d, want the default 40000 derived from the explicit yellow", got.RedTokens)
	}
	if got.YellowTurns != 22 {
		t.Fatalf("yellow turns = %d, want the tuned 22", got.YellowTurns)
	}
}

func TestTuneFastBreakerNeverInvertsRed(t *testing.T) {
	cfg := spec.ModelConfig{FastBreaker: &spec.FastBreaker{
		AutoTune:     true,
		YellowTokens: 32000,
		RedTokens:    32000,
		YellowTurns:  10,
		RedTurns:     10,
	}}
	base := cfg.FastBreakerConfig()
	got, _ := TuneFastBreaker(base, spec.FastBreaker{}, fastFlatHistory(10, 100, 1))
	if got.YellowTurns != 5 || got.RedTurns != 10 {
		t.Fatalf("tuned turns = %d/%d, want 5/10 with red above yellow", got.YellowTurns, got.RedTurns)
	}
	if got.YellowTokens != 16000 || got.RedTokens != 32000 {
		t.Fatalf("tuned tokens = %d/%d, want 16000/32000", got.YellowTokens, got.RedTokens)
	}
	if got.RedTurns <= got.YellowTurns || got.RedTokens < got.YellowTokens {
		t.Fatalf("tuned limits = %+v, want red above yellow", got)
	}
}

func TestTuneFastBreakerIgnoresUnknownOutcomesAndZeroPeaks(t *testing.T) {
	base := fastTunedBase()
	entries := fastFlatHistory(10, 0, 0)
	entries = append(entries, fastCompleteHistory([]int64{900000}, []int{100})...)
	got, samples := TuneFastBreaker(base, spec.FastBreaker{}, entries)
	if samples != 11 {
		t.Fatalf("samples = %d, want 11", samples)
	}
	if got.YellowTokens != 32000 || got.YellowTurns != 12 {
		t.Fatalf("zero peaks and turns must keep the base tokens and turns: %+v", got)
	}
}

func TestStageContractsMatchPipelineSchemas(t *testing.T) {
	stages := []spec.StageID{
		spec.StageResearch,
		spec.StageDesign,
		spec.StagePlan,
		spec.StageExecute,
	}
	for i, stage := range stages {
		path := fmt.Sprintf("workflows/endmin/stages/%02d_%s/CONTEXT.md", i+1, stage)
		data, err := fs.ReadFile(AssetFiles(), path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		headings, outcomes := outputSection(t, path, string(data))
		schema, ok := spec.LookupSchema(stage)
		if !ok {
			t.Fatalf("pipeline.Lookup(%q) missing", stage)
		}
		if !slices.Equal(headings, schema.Headings) {
			t.Errorf("%s headings = %v, want %v", path, headings, schema.Headings)
		}
		if want := schema.OutcomeEnum(); !slices.Equal(outcomes, want) {
			t.Errorf("%s outcomes = %v, want %v", path, outcomes, want)
		}
	}
}

func outputSection(t *testing.T, path, doc string) ([]string, []string) {
	t.Helper()
	var headings, outcomes []string
	found := false
	for line := range strings.SplitSeq(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			if found {
				break
			}
			if strings.EqualFold(strings.TrimSpace(trimmed[3:]), "output") {
				found = true
			}
			continue
		}
		if !found || trimmed == "" {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "- Headings:"):
			if headings != nil {
				t.Fatalf("%s has duplicate Headings lines", path)
			}
			headings = splitSectionList(strings.TrimPrefix(trimmed, "- Headings:"))
		case strings.HasPrefix(trimmed, "- Outcomes:"):
			if outcomes != nil {
				t.Fatalf("%s has duplicate Outcomes lines", path)
			}
			outcomes = splitSectionList(strings.TrimPrefix(trimmed, "- Outcomes:"))
		default:
			t.Fatalf("%s has an unexpected line in ## Output: %q", path, trimmed)
		}
	}
	if !found {
		t.Fatalf("%s has no ## Output section", path)
	}
	if headings == nil || outcomes == nil {
		t.Fatalf("%s: headings = %v, outcomes = %v", path, headings, outcomes)
	}
	return headings, outcomes
}

func splitSectionList(value string) []string {
	var out []string
	for part := range strings.SplitSeq(value, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func TestSelfGraph(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("the self graph walks the whole module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	graph, err := BuildCodeGraph(context.Background(), "../../..", CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(graph.Decls) < 100 {
		t.Fatalf("decls = %d, want a populated module graph", len(graph.Decls))
	}
	var decode Decl
	found := false
	for _, decl := range graph.Symbols("DecodeArgs", 20) {
		if decl.Name != "DecodeArgs" {
			continue
		}
		decode = decl
		found = true
		break
	}
	if !found {
		t.Fatal("llm.DecodeArgs is missing from the graph")
	}
	if !strings.HasPrefix(decode.File, "internal/llm/") {
		t.Fatalf("DecodeArgs file = %q", decode.File)
	}
	scout, err := graph.Definition("ScoutSearch")
	if err != nil {
		candidates := graph.Symbols("Scout", 20)
		for _, candidate := range candidates {
			callers, callErr := graph.Callers(candidate.ID, 1)
			if callErr == nil && len(callers) > 0 {
				scout = candidate
				err = nil
				break
			}
		}
	}
	if err != nil {
		t.Fatalf("no worker scout symbol with callers: %v", err)
	}
	callers, err := graph.Callers(scout.ID, 1)
	if err != nil {
		t.Fatalf("callers: %v", err)
	}
	if len(callers) == 0 {
		t.Fatalf("%s has no callers", scout.ID)
	}
}

const (
	testRun      = "run-abc123"
	testCwd      = "/repo/project"
	uniquePhrase = "quantum flux capacitor"
)

func openDB(t *testing.T) *base.DB {
	t.Helper()
	db, err := base.OpenDB(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return db
}

func fixtureDocs() []KnowledgeDoc {
	return []KnowledgeDoc{{
		Stage: "research",
		File:  "01_research/output/research.md",
		Markdown: "# Findings\n\n" +
			"## Evidence\n\n" +
			"- retry.go:4 runs the retry loop in Scheduler.Run.\n" +
			"- retry.go:40 caps backoff; the " + uniquePhrase + " gates retries during cold start.\n\n" +
			"## Open questions\n\n" +
			"- Does `RetryPolicy` cover the cold start path?\n",
	}}
}

func TestIndexBuildsChunksEntitiesAndVectors(t *testing.T) {
	db := openDB(t)
	stats, err := NewKnowledgeIndexer(db).Index(context.Background(), testRun, testCwd, fixtureDocs())
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	if stats.Chunks == 0 || stats.Entities == 0 {
		t.Fatalf("stats = %+v, want chunks and entities", stats)
	}
	counts := map[string]int{}
	err = db.View(func(tx *base.Tx) error {
		for _, bucket := range []string{KnowledgeChunkBucket, KnowledgeEntityBucket, KnowledgeVectorBucket} {
			if err := tx.Scan(bucket, testRun+"/", func(string, []byte) error {
				counts[bucket]++
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if counts[KnowledgeChunkBucket] != stats.Chunks || counts[KnowledgeVectorBucket] != stats.Chunks {
		t.Fatalf("counts = %+v, chunks with vectors = %d", counts, stats.Chunks)
	}
	if counts[KnowledgeEntityBucket] != stats.Entities {
		t.Fatalf("entity count = %d, want %d", counts[KnowledgeEntityBucket], stats.Entities)
	}
	entities, err := NewKnowledgeOverlay(db).entities(testRun)
	if err != nil {
		t.Fatalf("entities: %v", err)
	}
	for _, key := range []string{"file:retry.go", "sym:Scheduler.Run", "sym:RetryPolicy"} {
		if _, ok := entities[key]; !ok {
			t.Fatalf("missing entity %q in %v", key, entities)
		}
	}
	if entities["file:retry.go"].Count != 2 {
		t.Fatalf("file:retry.go count = %d, want 2", entities["file:retry.go"].Count)
	}
}

func TestIndexReplacesPriorKeys(t *testing.T) {
	db := openDB(t)
	indexer := NewKnowledgeIndexer(db)
	first, err := indexer.Index(context.Background(), testRun, testCwd, fixtureDocs())
	if err != nil {
		t.Fatalf("first index: %v", err)
	}
	second, err := indexer.Index(context.Background(), testRun, testCwd, fixtureDocs())
	if err != nil {
		t.Fatalf("second index: %v", err)
	}
	if first != second {
		t.Fatalf("reindex stats = %+v, want %+v", second, first)
	}
	var chunks int
	err = db.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeChunkBucket, testRun+"/", func(string, []byte) error {
			chunks++
			return nil
		})
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if chunks != first.Chunks {
		t.Fatalf("chunks after reindex = %d, want %d", chunks, first.Chunks)
	}
}

func TestSearchUniquePhraseTopOne(t *testing.T) {
	db := openDB(t)
	if _, err := NewKnowledgeIndexer(db).Index(context.Background(), testRun, testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index: %v", err)
	}
	hits, err := KnowledgeSearch(context.Background(), db, uniquePhrase, KnowledgeScopeRun, testRun, testCwd, 3)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("no hits")
	}
	top := hits[0]
	if top.Heading != "Findings > Evidence" || !strings.Contains(top.Text, uniquePhrase) {
		t.Fatalf("top hit = %+v, want the chunk containing %q", top, uniquePhrase)
	}
	if top.File != "01_research/output/research.md" || top.Stage != "research" {
		t.Fatalf("top hit source = %+v", top)
	}
}

func TestProjectScopeFiltersByCwd(t *testing.T) {
	db := openDB(t)
	indexer := NewKnowledgeIndexer(db)
	ctx := context.Background()
	other := []KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- alpha beta gamma delta.\n"}}
	foreign := []KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- the " + uniquePhrase + " lives elsewhere.\n"}}
	if _, err := indexer.Index(ctx, "run-aaa111", testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index a: %v", err)
	}
	if _, err := indexer.Index(ctx, "run-bbb222", testCwd, other); err != nil {
		t.Fatalf("index b: %v", err)
	}
	if _, err := indexer.Index(ctx, "run-ccc333", "/elsewhere", foreign); err != nil {
		t.Fatalf("index c: %v", err)
	}
	project, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeProject, "run-bbb222", testCwd, 10)
	if err != nil {
		t.Fatalf("project search: %v", err)
	}
	if len(project) != 1 || project[0].Run != "run-aaa111" {
		t.Fatalf("project hits = %+v, want only run-aaa111", project)
	}
	run, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeRun, "run-bbb222", testCwd, 10)
	if err != nil {
		t.Fatalf("run search: %v", err)
	}
	if len(run) != 0 {
		t.Fatalf("run hits = %+v, want none", run)
	}
	if _, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeProject, "run-bbb222", "/other-cwd", 10); err != nil {
		t.Fatalf("empty project search: %v", err)
	}
}

func TestOverlayRendersKnowledge(t *testing.T) {
	db := openDB(t)
	if _, err := NewKnowledgeIndexer(db).Index(context.Background(), testRun, testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index: %v", err)
	}
	overlay := NewKnowledgeOverlay(db)
	index, ok := overlay.Synthesize("runs/" + testRun + "/knowledge/index.md")
	if !ok {
		t.Fatal("missing knowledge index")
	}
	if !strings.Contains(string(index), "file:retry.go") {
		t.Fatalf("index = %q, want the Evidence file entity", index)
	}
	entity, ok := overlay.Synthesize("runs/" + testRun + "/knowledge/entities/" + slug("file:retry.go") + ".md")
	if !ok || !strings.Contains(string(entity), "retry.go") {
		t.Fatalf("entity page = %q, %v", entity, ok)
	}
	chunk, ok := overlay.Synthesize("runs/" + testRun + "/knowledge/chunks/1.md")
	if !ok || !strings.Contains(string(chunk), uniquePhrase) {
		t.Fatalf("chunk page = %q, %v", chunk, ok)
	}
	entries := overlay.List("runs/" + testRun)
	if names := dirNames(entries); names != "knowledge" {
		t.Fatalf("run listing = %v, want knowledge", names)
	}
	entries = overlay.List("runs/" + testRun + "/knowledge")
	if names := dirNames(entries); names != "index.md,entities,chunks" {
		t.Fatalf("knowledge listing = %v", names)
	}
	if _, ok := overlay.Synthesize("runs/run-missing/knowledge/index.md"); ok {
		t.Fatal("synthesized an index for a run without one")
	}
}

func TestReindexKeepsProjectStatsAndScores(t *testing.T) {
	db := openDB(t)
	indexer := NewKnowledgeIndexer(db)
	ctx := context.Background()
	if _, err := indexer.Index(ctx, testRun, testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index once: %v", err)
	}
	onceStats := projectCorpusOf(t, db, testCwd)
	onceHits, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeRun, testRun, testCwd, 3)
	if err != nil {
		t.Fatalf("search once: %v", err)
	}
	for i := range 2 {
		if _, err := indexer.Index(ctx, testRun, testCwd, fixtureDocs()); err != nil {
			t.Fatalf("reindex %d: %v", i, err)
		}
	}
	againStats := projectCorpusOf(t, db, testCwd)
	if !reflect.DeepEqual(onceStats, againStats) {
		t.Fatalf("project stats after reindex = %+v, want %+v", againStats, onceStats)
	}
	againHits, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeRun, testRun, testCwd, 3)
	if err != nil {
		t.Fatalf("search after reindex: %v", err)
	}
	if len(againHits) != len(onceHits) {
		t.Fatalf("hits after reindex = %+v, want %+v", againHits, onceHits)
	}
	for i := range onceHits {
		if onceHits[i] != againHits[i] {
			t.Fatalf("hits after reindex = %+v, want %+v", againHits, onceHits)
		}
	}
}

func TestReindexKeepsOtherRunContribution(t *testing.T) {
	db := openDB(t)
	indexer := NewKnowledgeIndexer(db)
	ctx := context.Background()
	other := []KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- the holographic lattice guards the parser.\n"}}
	if _, err := indexer.Index(ctx, "run-aaa111", testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index a: %v", err)
	}
	if _, err := indexer.Index(ctx, "run-bbb222", testCwd, other); err != nil {
		t.Fatalf("index b: %v", err)
	}
	before := projectCorpusOf(t, db, testCwd)
	if _, err := indexer.Index(ctx, "run-aaa111", testCwd, fixtureDocs()); err != nil {
		t.Fatalf("reindex a: %v", err)
	}
	after := projectCorpusOf(t, db, testCwd)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("project stats after reindex = %+v, want %+v", after, before)
	}
	hits, err := KnowledgeSearch(ctx, db, "holographic lattice", KnowledgeScopeProject, "run-aaa111", testCwd, 5)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) == 0 || hits[0].Run != "run-bbb222" {
		t.Fatalf("hits = %+v, want run-bbb222 from the other contribution", hits)
	}
}

func projectCorpusOf(t *testing.T, db *base.DB, cwd string) corpus {
	t.Helper()
	var got corpus
	var found bool
	err := db.View(func(tx *base.Tx) error {
		raw, ok := tx.Get(KnowledgeVectorBucket, corpusKey(cwd))
		found = ok
		if !ok {
			return nil
		}
		return json.Unmarshal(raw, &got)
	})
	if err != nil {
		t.Fatalf("load project corpus: %v", err)
	}
	if !found {
		t.Fatalf("missing project corpus for %s", cwd)
	}
	return got
}

func TestIndexerWithoutStore(t *testing.T) {
	if _, err := NewKnowledgeIndexer(nil).Index(context.Background(), testRun, testCwd, nil); err == nil {
		t.Fatal("index without a store must fail")
	}
	if _, err := KnowledgeSearch(context.Background(), nil, "q", KnowledgeScopeRun, testRun, testCwd, 1); err == nil {
		t.Fatal("search without a store must fail")
	}
}

func dirNames(entries []fs.DirEntry) string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return strings.Join(names, ",")
}

func TestVectorRoundTrip(t *testing.T) {
	value := encodeVector(embedderID, []float32{0.5, -0.25, 1})
	id, vector, err := decodeVector(value)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if id != embedderID || len(vector) != 3 || vector[0] != 0.5 || vector[1] != -0.25 || vector[2] != 1 {
		t.Fatalf("round trip = %q %v", id, vector)
	}
	if _, _, err := decodeVector([]byte("no-terminator")); err == nil {
		t.Fatal("decode of a corrupt vector must fail")
	}
	if got := len(terms("One two three")); got != 5 {
		t.Fatalf("terms = %d, want 5 unigrams and bigrams", got)
	}
	if raw, err := json.Marshal(corpus{Docs: 1, DF: []int{1}}); err != nil || len(raw) == 0 {
		t.Fatalf("corpus marshal = %q, %v", raw, err)
	}
}
