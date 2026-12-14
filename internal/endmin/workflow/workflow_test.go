package workflow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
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
	execMarker := ports.Marker{ID: "run-abc123", Stage: 3}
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

	resMarker := ports.Marker{ID: "run-abc123", Stage: 0}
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

	if blk := BindStageWorker(ports.Marker{ID: "run-abc123", Stage: 1}, &WorkerParams{Prompt: "Check source"}); blk == nil || !blk.Block || blk.Reason != ErrWorkerResearchOnly {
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
	resMarker := ports.Marker{ID: "run-abc123", Stage: 0}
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

func TestRequestsStageMove(t *testing.T) {
	for _, input := range []string{"skip to execute", "go back to the previous stage", "redo the plan", "jump to design"} {
		if !RequestsStageMove(input) {
			t.Errorf("RequestsStageMove(%q) = false, want true", input)
		}
	}
	for _, input := range []string{"pause", "pause the workflow", "stop the run", "resume", "continue the workflow", "abort the run"} {
		if RequestsStageMove(input) {
			t.Errorf("RequestsStageMove(%q) = true, want false", input)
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
