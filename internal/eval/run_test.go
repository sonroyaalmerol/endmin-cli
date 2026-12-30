package eval_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

const (
	reviewerModel = "zai/glm-5.3-flash"
	threeStepPlan = "## Steps\n1. Add alpha-step.\n2. Add beta-step.\n3. Add gamma-step.\n\n## Verification\ngo test ./...\n\n## Risks\nnone\n"
)

type gitOnly struct{}

func (gitOnly) Run(ctx context.Context, name string, args []string, opts adapter.RunOpts, onLine func(string)) (adapter.Result, error) {
	if name != "git" {
		return adapter.Result{}, nil
	}
	return execrun.Runner{}.Run(ctx, name, args, opts, onLine)
}

type run struct {
	t        *testing.T
	agentDir string
	project  string
	id       string
	fake     *testkit.FakePorts
	model    *scriptedModel
	models   spec.ModelConfig
	store    workflow.Store
	metrics  *testkit.MetricsRecorder
	engine   *coding.Engine
}

func startRun(t *testing.T, plan string, configure func(*spec.ModelConfig)) *run {
	t.Helper()
	testkit.RequireGit(t)
	project, model := scriptedRepository(t, limitFiles)
	r := &run{t: t, agentDir: t.TempDir(), project: project, model: model, metrics: &testkit.MetricsRecorder{}}
	r.models = spec.ModelConfig{
		Roles: map[spec.Role][]string{
			spec.Implementer: {implementerModel},
			spec.Reviewer:    {reviewerModel},
			spec.Scout:       {reviewerModel},
		},
		Providers: map[string]spec.Provider{},
	}
	for _, provider := range []string{"zai", "custom"} {
		r.models.Providers[provider] = spec.Provider{BaseURL: model.url, Tools: spec.BoolPtr(true)}
		t.Setenv(spec.APIKeyEnvName(provider), testkit.TestKey)
	}
	if configure != nil {
		configure(&r.models)
	}
	r.fake = testkit.NewFakePorts(r.agentDir, project)
	r.fake.SetCurrentModel(&spec.Current{Provider: "zai", ID: "glm-5.4"})
	r.fake.FindFn = func(provider, id string) (spec.ModelRef, bool) {
		return spec.ModelRef{Provider: provider, ID: id}, true
	}
	r.fake.APIKeyFn = func(context.Context, string) (string, error) { return testkit.TestKey, nil }
	r.fake.AvailableFn = func(context.Context) ([]spec.Model, error) {
		return []spec.Model{{Provider: "zai", ID: "glm-5.4"}, {Provider: "zai", ID: "glm-5.3-flash"}, {Provider: "custom", ID: "small"}}, nil
	}
	r.fake.SelectFn = func(_ context.Context, _ string, options []string) (string, bool) { return options[0], true }
	r.store = workflow.New(r.agentDir, coding.Contracts())
	t.Cleanup(func() {
		if err := r.store.Close(); err != nil {
			t.Error(err)
		}
	})
	r.open()
	must.OK(t, r.engine.Start(t.Context(), adapter.Brief{Task: "Add the three steps.", Entry: "execute", Context: "The plan is settled."}))
	r.engine.OnSessionStart(t.Context())
	must.OK(t, r.engine.RunCommand(t.Context(), "workflow-begin", "--inherit"))
	marker, ok := workflow.StageMarker(r.fake)
	if !ok {
		t.Fatal("the run has no stage marker, want one in Execute")
	}
	r.id = marker.ID
	r.writePlan(plan)
	return r
}

func (r *run) open() {
	r.t.Helper()
	r.engine = coding.New(r.fake, gitOnly{}, llm.DefaultDoer(), coding.Config{AgentDir: r.agentDir, Models: func() spec.ModelConfig { return r.models }, Metrics: r.metrics})
	engine := r.engine
	r.t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			r.t.Error(err)
		}
	})
}

func (r *run) restart() {
	r.t.Helper()
	must.OK(r.t, r.engine.Close())
	r.open()
	r.engine.OnSessionStart(r.t.Context())
}

func (r *run) writePlan(plan string) {
	r.t.Helper()
	must.OK(r.t, r.store.WriteFile(r.store.ArtifactPath(r.id, workflow.StagePlan), []byte(plan), 0o600))
}

func (r *run) execute(ctx context.Context, tool, params string) adapter.ToolResult {
	r.t.Helper()
	res, err := r.engine.Execute(ctx, tool, "call-1", []byte(params), nil)
	must.OK(r.t, err)
	return res
}

func (r *run) state() workflow.State {
	r.t.Helper()
	state, err := r.store.ReadState(r.id)
	must.OK(r.t, err)
	return state
}

func (r *run) workingContext(steered ...working.Correction) string {
	r.t.Helper()
	text, err := r.engine.WorkingContext(r.t.Context(), steered)
	must.OK(r.t, err)
	return text
}

type workers struct {
	implement func(pass int, request chatRequest) string
	review    func(request chatRequest) (string, string)
}

func (r *run) staff(w workers) {
	passes := 0
	r.model.script(func(_ int, request chatRequest) string {
		if request.offers("write") {
			passes++
			return w.implement(passes, request)
		}
		if request.offers("review_diff") && request.lastToolText() == "" {
			return testkit.LLMToolCall("inspect", "review_diff", `{"offset":1}`)
		}
		verdict, findings := w.review(request)
		if verdict == "approve" && request.offers("review_diff") {
			path, _, _ := strings.Cut(strings.TrimSpace(request.lastToolText()), "\n")
			findings += "\nChecked the declaration in " + path
		}
		return testkit.LLMSubmit("## Verdict\n"+verdict+"\n\n## Findings\n"+findings, verdict)
	})
}

func (r *run) newFile(pass int) string {
	name := fmt.Sprintf("limit/pass%d.go", pass)
	writeFiles(r.t, r.project, map[string]string{name: fmt.Sprintf("package limit\n\nconst pass%d = %d\n", pass, pass)})
	return testkit.LLMSubmit(doneReport, "done")
}

func approve(chatRequest) (string, string) { return "approve", "none" }

func TestARestartedRunResumesAtTheFirstUnapprovedStep(t *testing.T) {
	r := startRun(t, threeStepPlan, nil)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	r.staff(workers{review: approve, implement: func(pass int, _ chatRequest) string {
		if pass == 2 {
			stop()
		}
		return r.newFile(pass)
	}})
	if _, err := r.engine.Execute(ctx, "implement_plan", "call-1", []byte(`{}`), nil); err == nil {
		t.Fatal("implement_plan returned no error, want it interrupted during step 2")
	}
	r.restart()
	resumed := r.workingContext()
	if strings.Contains(resumed, "alpha-step") || !strings.Contains(resumed, "beta-step") {
		t.Fatalf("working context after the restart = %q, want step 2 pending and step 1 done", resumed)
	}
	r.staff(workers{review: approve, implement: func(pass int, _ chatRequest) string { return r.newFile(pass + 2) }})
	res := r.execute(t.Context(), "implement_plan", `{"from":2}`)
	if state := r.state(); res.IsError || !state.PlanApprovals[1] || !state.PlanApprovals[2] || !state.PlanApprovals[3] {
		t.Errorf("result = %q, approvals = %v, want all three steps approved", res.Text, state.PlanApprovals)
	}
}

func TestChangedRequirementsReopenApprovedStepsAndListTheCorrection(t *testing.T) {
	r := startRun(t, threeStepPlan, nil)
	r.staff(workers{review: approve, implement: func(pass int, _ chatRequest) string { return r.newFile(pass) }})
	r.execute(t.Context(), "implement_plan", `{}`)
	if before := r.workingContext(); strings.Contains(before, "alpha-step") {
		t.Fatalf("working context = %q, want no approved step pending before the change", before)
	}
	r.writePlan(strings.Replace(threeStepPlan, "gamma-step", "delta-step", 1))
	after := r.workingContext(working.Correction{At: time.Unix(1, 0), Label: "Execute", Text: "Use delta, not gamma."})
	for _, want := range []string{"alpha-step", "delta-step", "Use delta, not gamma."} {
		if !strings.Contains(after, want) {
			t.Errorf("working context = %q, want %q since the plan changed", after, want)
		}
	}
}

func TestARejectedPassIsSentBackAndReviewedWithItsFix(t *testing.T) {
	r := startRun(t, threeStepPlan, nil)
	var asked, reviewed []string
	r.staff(workers{
		implement: func(pass int, request chatRequest) string {
			asked = append(asked, request.text("user"))
			return r.newFile(pass)
		},
		review: func(request chatRequest) (string, string) {
			reviewed = append(reviewed, request.text("user"))
			if len(reviewed) == 1 {
				return "changes", "limit/pass1.go:3 has the wrong constant"
			}
			return "approve", "none"
		},
	})
	res := r.execute(t.Context(), "implement_plan", `{}`)
	if !strings.Contains(res.Text, "Step 1 of 3 approved after 2 passes") {
		t.Fatalf("result = %q, want step 1 approved on its second pass", res.Text)
	}
	if !strings.Contains(asked[1], "has the wrong constant") {
		t.Errorf("fix pass was asked %q, want the reviewer's finding", asked[1])
	}
	if !strings.Contains(reviewed[1], "pass1") || !strings.Contains(reviewed[1], "pass2") {
		t.Errorf("second review read %q, want the rejected file and its fix", reviewed[1])
	}
}

func TestAPassRejectedTwiceIsFixedFromTheLatestFindings(t *testing.T) {
	r := startRun(t, threeStepPlan, nil)
	findings := []string{"limit/pass1.go:3 has the wrong constant", "limit/pass2.go:3 repeats the first one"}
	var asked []string
	reviews := 0
	r.staff(workers{
		implement: func(pass int, request chatRequest) string {
			asked = append(asked, request.text("user"))
			return r.newFile(pass)
		},
		review: func(chatRequest) (string, string) {
			reviews++
			if reviews <= len(findings) {
				return "changes", findings[reviews-1]
			}
			return "approve", "none"
		},
	})
	res := r.execute(t.Context(), "implement_plan", `{}`)
	if !strings.Contains(res.Text, "Step 1 of 3 approved after 3 passes") {
		t.Fatalf("result = %q, want step 1 approved on its third pass", res.Text)
	}
	for i, finding := range findings {
		if !strings.Contains(asked[i+1], finding) {
			t.Errorf("fix pass %d was asked %q, want %q", i+1, asked[i+1], finding)
		}
	}
	if state := r.state(); state.PassReviewPending != "" {
		t.Errorf("review still pending: %q", state.PassReviewPending)
	}
}

func TestTheDeltaTellsWorkerFilesFromOthers(t *testing.T) {
	r := startRun(t, threeStepPlan, nil)
	r.staff(workers{review: approve, implement: func(pass int, _ chatRequest) string { return r.newFile(pass) }})
	r.execute(t.Context(), "implement_worker", `{"prompt":"Add the first file."}`)
	writeFiles(t, r.project, map[string]string{"limit/theirs.go": "package limit\n"})
	got := r.execute(t.Context(), "workflow_delta", `{"since":"review"}`).Text
	if !strings.Contains(got, "another agent: limit/theirs.go\n") || !strings.Contains(got, "1 files changed since the last review") {
		t.Errorf("delta = %q, want the approved file left out and the other one named", got)
	}
}

func TestADiscoveryWorkerCannotChangeTheWorkspace(t *testing.T) {
	r := startRun(t, threeStepPlan, nil)
	r.model.script(inTurn(t,
		say(call("write", `{"path":"limit/new.go","content":"package limit\n"}`)),
		say(editCall(t, limitFile, "return v", "return 0")),
		say(testkit.LLMSubmitValue("## Findings\nSee go.mod:1.", "advance", `{"paths":[{"path":"go.mod"}]}`)),
	))
	res := r.execute(t.Context(), "discover_worker", `{"prompt":"Describe the limit package."}`)
	if res.IsError {
		t.Fatalf("discovery = %q, want its report", res.Text)
	}
	requests := r.model.seen()
	refusals := []string{requests[1].lastToolText(), requests[2].lastToolText()}
	if slices.ContainsFunc(refusals, func(text string) bool { return !strings.Contains(text, "unknown tool") }) {
		t.Errorf("writes answered %q, want both tools unknown to a discovery worker", refusals)
	}
	if got := readFile(t, r.project, limitFile); got != limitFiles[limitFile] {
		t.Errorf("limit.go = %q, want it unchanged", got)
	}
}
