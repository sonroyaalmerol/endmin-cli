package coding_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func planEnv(t *testing.T, plan string, review func(prompt string) (string, string)) (*env, string, *[]string) {
	t.Helper()
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.3-flash"}
	e := newEnvWithModels(t, cfg)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	must(t, e.store.WriteFile(e.store.ArtifactPath(id, workflow.StagePlan), []byte(plan), 0o600))
	var asked []string
	passes := 0
	e.set(func() {
		e.llmScript = func(_ int, request map[string]any) string {
			if testkit.LLMStage(request) == "implement" {
				passes++
				prompt := e.reviewSaw(id, request)
				asked = append(asked, prompt)
				name := filepath.Join(e.project, "pass"+strings.Repeat("i", passes)+".go")
				if err := os.WriteFile(name, []byte("package retry\n"), 0o600); err != nil {
					t.Error(err)
				}
				return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nRan focused tests.", "done")
			}
			verdict, findings := review(e.reviewSaw(id, request))
			return testkit.LLMSubmit("## Verdict\n"+verdict+"\n\n## Findings\n"+findings, verdict)
		}
	})
	return e, id, &asked
}

const threeSteps = "## Steps\n1. Add alpha-step.\n2. Add beta-step.\n3. Add gamma-step.\n\n## Verification\ngo test\n\n## Risks\nnone\n"

func TestImplementPlanRunsEachStepAndSendsRequestedChangesBack(t *testing.T) {
	fixed := false
	e, id, asked := planEnv(t, threeSteps, func(prompt string) (string, string) {
		if strings.Contains(prompt, "beta-step") && !fixed {
			fixed = true
			return "changes", "beta.go:3 misses the nil check"
		}
		return "approve", "none"
	})
	res, err := e.execute("implement_plan", `{}`)
	must(t, err)
	if res.IsError || strings.Count(res.Text, "approved after") != 3 || !strings.Contains(res.Text, "Step 2 of 3 approved after 2 passes") {
		t.Fatalf("result = %s, want three approved steps, the second after a fix", res.Text)
	}
	if calls := e.readState(id).ImplementCalls; calls != 4 {
		t.Fatalf("%d implementation passes, want 4", calls)
	}
	if !askedFor(*asked, "Fix what the reviewer found in step 2 of 3", "misses the nil check") || !askedFor(*asked, "step 1 of 3", "alpha-step") {
		t.Fatalf("the passes were asked %q", *asked)
	}
}

func TestImplementPlanStopsAtAStepItCannotSettle(t *testing.T) {
	e, id, _ := planEnv(t, threeSteps, func(prompt string) (string, string) {
		if strings.Contains(prompt, "beta-step") {
			return "changes", "still wrong"
		}
		return "approve", "none"
	})
	res, err := e.execute("implement_plan", `{}`)
	must(t, err)
	if !strings.Contains(res.Text, "Step 1 of 3 approved") || !strings.Contains(res.Text, "Stopped at step 2 of 3") || strings.Contains(res.Text, "Step 3 of 3") {
		t.Fatalf("result = %s, want step 1 done and a stop at step 2", res.Text)
	}
	if calls := e.readState(id).ImplementCalls; calls != 4 {
		t.Fatalf("%d implementation passes, want one for step 1 and three for step 2", calls)
	}
	again, err := e.execute("implement_plan", `{"from":3}`)
	must(t, err)
	if !strings.Contains(again.Text, "Step 3 of 3 approved") || strings.Contains(again.Text, "Step 1 of 3") {
		t.Fatalf("resumed result = %s, want only step 3", again.Text)
	}
}

func TestImplementPlanRefusesAPlanWithoutMarkedSteps(t *testing.T) {
	e, _, asked := planEnv(t, "## Steps\nDo it all.\n\n## Verification\ngo test\n\n## Risks\nnone\n", func(string) (string, string) { return "approve", "none" })
	res, err := e.execute("implement_plan", `{}`)
	must(t, err)
	if !res.IsError || !strings.Contains(res.Text, "implement_worker") || len(*asked) != 0 {
		t.Fatalf("result = %+v after %d passes, want a refusal that names implement_worker", res, len(*asked))
	}
}

func askedFor(prompts []string, parts ...string) bool {
	for _, prompt := range prompts {
		all := true
		for _, part := range parts {
			all = all && strings.Contains(prompt, part)
		}
		if all {
			return true
		}
	}
	return false
}

func TestImplementPlanResumesExhaustedStepBeforeReview(t *testing.T) {
	e, id, _ := planEnv(t, threeSteps, nil)
	turns, finals, reviews := 0, 0, 0
	resumed, reviewed := false, false
	e.set(func() {
		e.llmScript = func(_ int, req map[string]any) string {
			if testkit.LLMStage(req) == "review" {
				reviews++
				if reviews == 1 {
					reviewed = strings.Contains(e.reviewSaw(id, req), "const Partial = 1")
				}
				return testkit.LLMSubmit("## Verdict\napprove\n\n## Findings\nnone", "approve")
			}
			if req["tool_choice"] != "auto" {
				finals++
				return testkit.LLMToolCall("more", "list", `{"path":"."}`)
			}
			turns++
			if turns == 1 {
				if err := os.WriteFile(filepath.Join(e.project, "partial.go"), []byte("package retry\nconst Partial = 1\n"), 0600); err != nil {
					t.Error(err)
				}
			}
			if finals == 0 {
				return testkit.LLMToolCall("more", "read_file", `{"path":"partial.go"}`)
			}
			if reviews == 0 {
				prompt := e.reviewSaw(id, req)
				resumed = strings.Contains(prompt, "Continue this same step") && strings.Contains(prompt, "partial.go") && strings.Contains(prompt, "keep-constraint") && strings.Contains(prompt, "step 1 of 3")
			}
			return testkit.LLMSubmit("## Changes\nDone.\n\n## Checks\nVerified.", "done")
		}
	})
	res, err := e.execute("implement_plan", `{"notes":"keep-constraint"}`)
	must(t, err)
	state := e.readState(id)
	if !resumed || !reviewed || reviews != 3 || state.ImplementCalls != 4 || state.ImplementFailures != 0 || len(state.PassReviewFiles) != 0 || !strings.Contains(res.Text, "Step 3 of 3 approved") {
		t.Fatalf("resumed=%v reviewed=%v reviews=%d passes=%d failures=%d result=%s", resumed, reviewed, reviews, state.ImplementCalls, state.ImplementFailures, res.Text)
	}
}

func TestImplementPlanStopsAfterBoundedContinuations(t *testing.T) {
	e, id, _ := planEnv(t, threeSteps, nil)
	e.set(func() {
		e.llmScript = func(_ int, req map[string]any) string {
			return `{"choices":[{"message":{"role":"assistant","content":"I am finished."},"finish_reason":"stop"}]}`
		}
	})
	res, err := e.execute("implement_plan", `{"from":3}`)
	must(t, err)
	if state := e.readState(id); state.ImplementCalls != 3 || state.ImplementFailures != 3 || !strings.Contains(res.Text, "Stopped at step 3 of 3") || strings.Contains(res.Text, "from 4") {
		t.Fatalf("calls=%d failures=%d result=%s", state.ImplementCalls, state.ImplementFailures, res.Text)
	}
}

func TestImplementPlanDoesNotApproveOrRetryExplicitBlock(t *testing.T) {
	e, id, _ := planEnv(t, threeSteps, nil)
	e.set(func() {
		e.llmScript = func(_ int, req map[string]any) string {
			return testkit.LLMSubmit("## Changes\nCannot proceed.\n\n## Checks\nMissing fixture.", "blocked")
		}
	})
	res, err := e.execute("implement_plan", `{}`)
	must(t, err)
	if e.readState(id).ImplementCalls != 1 || !strings.Contains(res.Text, "Stopped at step 1") || !strings.Contains(res.Text, "Missing fixture") {
		t.Fatalf("result=%s", res.Text)
	}
}
