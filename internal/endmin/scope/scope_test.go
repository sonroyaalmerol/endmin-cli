package scope_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/scope"
)

func textReply(text string) ports.CompleteResponse {
	return ports.CompleteResponse{StopReason: "stop", Content: []ports.ContentBlock{{Type: "text", Text: text}}}
}

func scopeConfig(models ...string) modelconfig.Config {
	if len(models) == 0 {
		return modelconfig.Config{}
	}
	return modelconfig.Config{Roles: map[role.Role][]string{role.Classifier: models}}
}

func scopeOutput() pipeline.Output {
	return pipeline.Output{
		Stage:    pipeline.StageDesign,
		Outcome:  pipeline.OutcomeAdvance,
		Markdown: "## Decision\nUse approach B.\n",
	}
}

func TestJudgeReturnsAReviseVerdict(t *testing.T) {
	models := portstest.New("", "")
	var calls []ports.CompleteRequest
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		calls = append(calls, req)
		return textReply(`{"verdict":"revise","reason":"  cite the failing tests  "}`), nil
	}
	checker := scope.NewChecker(scopeConfig("zai/scope-model"), models)
	verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != pipeline.VerdictRevise || reason != "cite the failing tests" {
		t.Fatalf("verdict = %q %q, want revise with the reason", verdict, reason)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	if calls[0].Model != (ports.ModelRef{Provider: "zai", ID: "scope-model"}) {
		t.Fatalf("model = %+v", calls[0].Model)
	}
	if calls[0].ResponseFormat == nil || calls[0].ResponseFormat.Type != "json_schema" || !calls[0].ResponseFormat.Strict {
		t.Fatalf("response format = %+v, want a strict json schema", calls[0].ResponseFormat)
	}
}

func TestJudgeAcceptsAndNotifiesOnceWithoutAScopeModel(t *testing.T) {
	models := portstest.New("", "")
	var notices []string
	checker := scope.NewChecker(modelconfig.Config{}, models)
	checker.Notify = func(msg string) { notices = append(notices, msg) }
	for call := range 2 {
		verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
		if err != nil {
			t.Fatal(err)
		}
		if verdict != pipeline.VerdictAccept || reason != scope.VerdictReasonUnavailable {
			t.Fatalf("call %d: verdict = %q %q, want accept with the unavailable reason", call, verdict, reason)
		}
	}
	if !slices.Equal(notices, []string{scope.VerdictReasonUnavailable}) {
		t.Fatalf("notices = %v, want exactly one", notices)
	}
}

func TestJudgeWalksPastARateLimitedModel(t *testing.T) {
	models := portstest.New("", "")
	var tried []string
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		tried = append(tried, req.Model.Key())
		if req.Model.ID == "rate-limited" {
			return ports.CompleteResponse{}, &llm.HTTPError{Status: 429}
		}
		return textReply(`{"verdict":"accept","reason":"fits the contract"}`), nil
	}
	checker := scope.NewChecker(scopeConfig("zai/rate-limited", "zai/working"), models)
	verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != pipeline.VerdictAccept || reason != "fits the contract" {
		t.Fatalf("verdict = %q %q, want the second model's verdict", verdict, reason)
	}
	if !slices.Equal(tried, []string{"zai/rate-limited", "zai/working"}) {
		t.Fatalf("tried = %v, want the ordered pair", tried)
	}
}
