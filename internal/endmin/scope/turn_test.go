package scope_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/scope"
)

const (
	turnContract = "Design names the chosen approach and its trade-offs."
	turnSummary  = `read {"path":"design.md"}`
)

func TestTurnReturnsDrift(t *testing.T) {
	models := portstest.New("", "")
	var calls []ports.CompleteRequest
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		calls = append(calls, req)
		return textReply(`{"inScope":false,"reason":"edits the project source in Design"}`), nil
	}
	checker := scope.NewChecker(scopeConfig("zai/scope-model"), models)
	inScope, reason, err := checker.Turn(t.Context(), "design", turnContract, turnSummary)
	if err != nil {
		t.Fatal(err)
	}
	if inScope || reason != "edits the project source in Design" {
		t.Fatalf("turn = %v %q, want drift with the reason", inScope, reason)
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
	if calls[0].SystemPrompt != scope.TurnSystemPrompt {
		t.Fatalf("system prompt = %q, want the turn prompt", calls[0].SystemPrompt)
	}
	text := calls[0].Messages[0].Content
	for _, want := range []string{"Stage: design", turnContract, turnSummary} {
		if !strings.Contains(text, want) {
			t.Fatalf("content = %q, want %q", text, want)
		}
	}
}

func TestTurnFallsBackToAToolCall(t *testing.T) {
	models := portstest.New("", "")
	var calls []ports.CompleteRequest
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		calls = append(calls, req)
		if req.ResponseFormat != nil {
			return ports.CompleteResponse{}, &llm.HTTPError{Status: 400}
		}
		return ports.CompleteResponse{
			StopReason: "tool_calls",
			ToolCalls:  []ports.ToolCall{{Name: scope.ScopeTool, Arguments: `{"inScope":false,"reason":"replans in Execute"}`}},
		}, nil
	}
	checker := scope.NewChecker(scopeConfig("zai/scope-model"), models)
	inScope, reason, err := checker.Turn(t.Context(), "execute", turnContract, turnSummary)
	if err != nil {
		t.Fatal(err)
	}
	if inScope || reason != "replans in Execute" {
		t.Fatalf("turn = %v %q, want the tool-call drift", inScope, reason)
	}
	if len(calls) != 2 || calls[1].ResponseFormat != nil || len(calls[1].Tools) != 1 || calls[1].Tools[0].Name != scope.ScopeTool {
		t.Fatalf("fallback calls = %+v", calls)
	}
}

func TestTurnIsInScopeAndNotifiesOnceWithoutAScopeModel(t *testing.T) {
	models := portstest.New("", "")
	var notices []string
	checker := scope.NewChecker(modelconfig.Config{}, models)
	checker.Notify = func(msg string) { notices = append(notices, msg) }
	for call := range 2 {
		inScope, reason, err := checker.Turn(t.Context(), "plan", turnContract, turnSummary)
		if err != nil {
			t.Fatal(err)
		}
		if !inScope || reason != scope.VerdictReasonUnavailable {
			t.Fatalf("call %d: turn = %v %q, want in-scope with the unavailable reason", call, inScope, reason)
		}
	}
	if !slices.Equal(notices, []string{scope.VerdictReasonUnavailable}) {
		t.Fatalf("notices = %v, want exactly one", notices)
	}
}
