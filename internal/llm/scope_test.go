package llm_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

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

func TestJudgeReturnsAReviseVerdict(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var calls []spec.CompleteRequest
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		calls = append(calls, req)
		return scopeTextReply(`{"verdict":"revise","reason":"  cite the failing tests  "}`), nil
	}
	checker := llm.NewScopeChecker(scopeConfig("zai/scope-model"), models)
	verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != spec.VerdictRevise || reason != "cite the failing tests" {
		t.Fatalf("verdict = %q %q, want revise with the reason", verdict, reason)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	if calls[0].Model != (spec.ModelRef{Provider: "zai", ID: "scope-model"}) {
		t.Fatalf("model = %+v", calls[0].Model)
	}
	if calls[0].ResponseFormat == nil || calls[0].ResponseFormat.Type != "json_schema" || !calls[0].ResponseFormat.Strict {
		t.Fatalf("response format = %+v, want a strict json schema", calls[0].ResponseFormat)
	}
}

func TestJudgeAcceptsAndNotifiesOnceWithoutAScopeModel(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var notices []string
	checker := llm.NewScopeChecker(spec.ModelConfig{}, models)
	checker.Notify = func(msg string) { notices = append(notices, msg) }
	for call := range 2 {
		verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
		if err != nil {
			t.Fatal(err)
		}
		if verdict != spec.VerdictAccept || reason != llm.ScopeVerdictReasonUnavailable {
			t.Fatalf("call %d: verdict = %q %q, want accept with the unavailable reason", call, verdict, reason)
		}
	}
	if !slices.Equal(notices, []string{llm.ScopeVerdictReasonUnavailable}) {
		t.Fatalf("notices = %v, want exactly one", notices)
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
		return scopeTextReply(`{"verdict":"accept","reason":"fits the contract"}`), nil
	}
	checker := llm.NewScopeChecker(scopeConfig("zai/rate-limited", "zai/working"), models)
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
