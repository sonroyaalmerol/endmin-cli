package classifier_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

const (
	turnContract = "Design names the chosen approach and its trade-offs."
	turnSummary  = `read {"path":"design.md"}`
)

func TestTurnFallsBackToAToolCall(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var calls []spec.CompleteRequest
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		calls = append(calls, req)
		if req.ResponseFormat != nil {
			return spec.CompleteResponse{}, &llm.HTTPError{Status: 400}
		}
		return spec.CompleteResponse{
			StopReason: "tool_calls",
			ToolCalls:  []spec.ToolCall{{Name: classifier.AnswersTool, Arguments: `{"answers":[{"question":"in_scope","answer":"no","sure":true,"reason":"replans in Execute"}]}`}},
		}, nil
	}
	checker := classifier.NewScopeChecker(scopeConfig("zai/scope-model"), models)
	inScope, reason, err := checker.Turn(t.Context(), "execute", turnContract, turnSummary)
	if err != nil {
		t.Fatal(err)
	}
	if inScope || reason != "replans in Execute" {
		t.Fatalf("turn = %v %q, want the tool-call drift", inScope, reason)
	}
	if len(calls) != 2 || calls[1].ResponseFormat != nil || len(calls[1].Tools) != 1 || calls[1].Tools[0].Name != classifier.AnswersTool {
		t.Fatalf("fallback calls = %+v", calls)
	}
	if len(calls[1].Tools[0].Description.Sources()) == 0 {
		t.Fatalf("reply tool description = %q with no source, want one so the prompt checks cover it", calls[1].Tools[0].Description)
	}
}

func TestAToolWithoutADescriptionSendsNoDescriptionKey(t *testing.T) {
	wire, err := json.Marshal(spec.ToolSpec{Name: classifier.AnswersTool})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"name":"` + classifier.AnswersTool + `"}`; string(wire) != want {
		t.Fatalf("wire = %s, want %s with the description key omitted", wire, want)
	}
}

func TestTurnFallsBackWhenTheModelRefusesOutputConfig(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var calls []spec.CompleteRequest
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		calls = append(calls, req)
		if req.ResponseFormat != nil {
			return spec.CompleteResponse{StopReason: "error", ErrorMessage: "400 invalid request parameter output_config"}, nil
		}
		return spec.CompleteResponse{
			StopReason: "tool_calls",
			ToolCalls:  []spec.ToolCall{{Name: classifier.AnswersTool, Arguments: `{"answers":[{"question":"in_scope","answer":"no","sure":true,"reason":"replans in Execute"}]}`}},
		}, nil
	}
	checker := classifier.NewScopeChecker(scopeConfig("zai/scope-model"), models)
	inScope, reason, err := checker.Turn(t.Context(), "execute", turnContract, turnSummary)
	if err != nil {
		t.Fatal(err)
	}
	if inScope || reason != "replans in Execute" {
		t.Fatalf("turn = %v %q, want the tool-call drift", inScope, reason)
	}
	if len(calls) != 2 || calls[1].ResponseFormat != nil || len(calls[1].Tools) != 1 || calls[1].Tools[0].Name != classifier.AnswersTool {
		t.Fatalf("fallback calls = %+v", calls)
	}
}

func TestTurnIsInScopeAndNotifiesOnceWithoutAScopeModel(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var notices []string
	checker := classifier.NewScopeChecker(spec.ModelConfig{}, models)
	checker.Notify = func(msg string) { notices = append(notices, msg) }
	for call := range 2 {
		inScope, reason, err := checker.Turn(t.Context(), "plan", turnContract, turnSummary)
		if err != nil {
			t.Fatal(err)
		}
		if !inScope || reason != classifier.ScopeVerdictReasonUnavailable {
			t.Fatalf("call %d: turn = %v %q, want in-scope with the unavailable reason", call, inScope, reason)
		}
	}
	if !slices.Equal(notices, []string{classifier.ScopeVerdictReasonUnavailable}) {
		t.Fatalf("notices = %v, want exactly one", notices)
	}
}

func scopeTextReply(text string) spec.CompleteResponse {
	return spec.CompleteResponse{StopReason: "stop", Content: []spec.ContentBlock{{Type: "text", Text: text}}}
}

func scopeConfig(models ...string) spec.ModelConfig {
	if len(models) == 0 {
		return spec.ModelConfig{}
	}
	return spec.ModelConfig{Roles: map[spec.Role][]string{spec.Classifier: models}}
}

func scopeOutput() spec.StageOutput {
	return spec.StageOutput{
		Stage:    spec.StageDesign,
		Outcome:  spec.OutcomeAdvance,
		Markdown: "## Decision\nUse approach B.\n",
	}
}

func TestJudgeWalksPastARateLimitedModel(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var tried []string
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		tried = append(tried, req.Model.Key())
		if req.Model.ID == "rate-limited" {
			return spec.CompleteResponse{}, &llm.HTTPError{Status: 429}
		}
		return scopeTextReply(`{"answers":[{"question":"verdict","answer":"accept","sure":true,"reason":"fits the contract"}]}`), nil
	}
	checker := classifier.NewScopeChecker(scopeConfig("zai/rate-limited", "zai/working"), models)
	verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != spec.VerdictAccept || reason != "fits the contract" {
		t.Fatalf("verdict = %q %q, want the second model's verdict", verdict, reason)
	}
	if !slices.Equal(tried, []string{"zai/rate-limited", "zai/working"}) {
		t.Fatalf("tried = %v, want the ordered pair", tried)
	}
}

func TestAnUnsureJudgeDoesNotSendAStageBack(t *testing.T) {
	for _, tc := range []struct {
		sure bool
		want spec.Verdict
	}{{false, spec.VerdictAccept}, {true, spec.VerdictRevise}} {
		models := testkit.NewFakePorts("", "")
		models.CompleteFn = func(context.Context, spec.CompleteRequest) (spec.CompleteResponse, error) {
			return scopeTextReply(fmt.Sprintf(`{"answers":[{"question":"verdict","answer":"revise","sure":%t,"reason":"misses a step"}]}`, tc.sure)), nil
		}
		checker := classifier.NewScopeChecker(scopeConfig("zai/working"), models)
		verdict, _, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
		if err != nil || verdict != tc.want {
			t.Fatalf("sure=%v: verdict = %q, %v; want %q", tc.sure, verdict, err, tc.want)
		}
	}
}

func TestJudgeAsksAgainForANewProblem(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	replies := []string{
		"not json",
		`{"answers":[]}`,
		`{"answers":[{"question":"verdict","answer":"accept","sure":true,"reason":"fits the contract"}]}`,
	}
	calls := 0
	models.CompleteFn = func(context.Context, spec.CompleteRequest) (spec.CompleteResponse, error) {
		reply := replies[calls]
		calls++
		return scopeTextReply(reply), nil
	}
	checker := classifier.NewScopeChecker(scopeConfig("zai/working"), models)
	verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
	if err != nil || verdict != spec.VerdictAccept || reason != "fits the contract" {
		t.Fatalf("verdict = %q %q, err = %v; want the answer once each distinct problem is repaired", verdict, reason, err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3: two distinct parse problems then the valid reply", calls)
	}
}

func TestJudgeStopsWhenTheSameProblemRepeats(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	replies := []string{
		"not json",
		"still not json",
		`{"answers":[{"question":"verdict","answer":"accept","sure":true,"reason":"fits the contract"}]}`,
	}
	calls := 0
	models.CompleteFn = func(context.Context, spec.CompleteRequest) (spec.CompleteResponse, error) {
		reply := replies[calls]
		calls++
		return scopeTextReply(reply), nil
	}
	checker := classifier.NewScopeChecker(scopeConfig("zai/working"), models)
	verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != spec.VerdictAccept || reason != classifier.ScopeVerdictReasonUnavailable {
		t.Fatalf("verdict = %q %q, want the unavailable verdict after the same problem repeats", verdict, reason)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2: a repeated problem must not be repaired again", calls)
	}
}
