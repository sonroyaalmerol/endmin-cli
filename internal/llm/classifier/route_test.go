package classifier_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

var routeChoices = []classifier.RouteChoice{
	{Name: "coding", Description: "Changes to software in a Git repository."},
	{Name: "ops", Description: "Operating servers and services."},
}

func routeWith(t *testing.T, replies ...string) (string, string, int) {
	t.Helper()
	models := testkit.NewFakePorts("", "")
	calls := 0
	models.CompleteFn = func(_ context.Context, _ spec.CompleteRequest) (spec.CompleteResponse, error) {
		reply := replies[min(calls, len(replies)-1)]
		calls++
		return spec.CompleteResponse{StopReason: "stop", Content: []spec.ContentBlock{{Type: "text", Text: reply}}}, nil
	}
	checker := classifier.NewScopeChecker(scopeConfig("zai/router"), models)
	pick, reason, err := checker.Route(t.Context(), "restart nginx on staging", "coding", routeChoices)
	if err != nil && pick != "coding" {
		t.Fatalf("Route = %q with error %v; a failed check must keep the current type", pick, err)
	}
	return pick, reason, calls
}

func TestRoutePicksAConfidentType(t *testing.T) {
	pick, reason, _ := routeWith(t, `{"answers":[{"question":"workflow","answer":"ops","sure":true,"reason":"it restarts a service"}]}`)
	if pick != "ops" || reason != "it restarts a service" {
		t.Fatalf("Route = %q %q, want ops", pick, reason)
	}
}

func TestAnAnswerInAFenceCounts(t *testing.T) {
	pick, _, calls := routeWith(t, "Here it is:\n```json\n{\"answers\":[{\"question\":\"workflow\",\"answer\":\"ops\",\"sure\":true,\"reason\":\"a service\"}]}\n```")
	if pick != "ops" || calls != 1 {
		t.Fatalf("Route = %q after %d calls", pick, calls)
	}
}

// decider is a host with a decision model.
type decider struct {
	*testkit.FakePorts
	answer llm.DecideAnswer
	asked  llm.DecideRequest
}

func (d *decider) Decide(_ context.Context, req llm.DecideRequest) ([]llm.DecideAnswer, error) {
	d.asked = req
	return []llm.DecideAnswer{d.answer}, nil
}

// What asks is the same for a decision model, and so is what it gets.
func TestADecisionModelAnswersWithAReasonToo(t *testing.T) {
	d := &decider{FakePorts: testkit.NewFakePorts("", ""), answer: llm.DecideAnswer{Name: "workflow", Choice: "ops", Probabilities: map[string]float64{"ops": 0.9}}}
	pick, reason, err := classifier.NewScopeChecker(scopeConfig("ollama-cloud/clef"), d).Route(t.Context(), "restart nginx", "coding", routeChoices)
	if err != nil || pick != "ops" || reason != "Operating servers and services, 90% sure" || !strings.Contains(d.asked.State, "restart nginx") {
		t.Fatalf("%q %q %v, asked %+v", pick, reason, err, d.asked)
	}
	d.answer = llm.DecideAnswer{Name: "in_scope", Yes: 0.35}
	if in, _, _ := classifier.NewScopeChecker(scopeConfig("ollama-cloud/clef"), d).Turn(t.Context(), "plan", turnContract, turnSummary); !in {
		t.Fatal("a drift that is not plain steers the agent")
	}
	d.answer = llm.DecideAnswer{Name: "in_scope", Yes: 0.2}
	in, reason, err := classifier.NewScopeChecker(scopeConfig("ollama-cloud/clef"), d).Turn(t.Context(), "plan", turnContract, turnSummary)
	if err != nil || in || !strings.HasSuffix(reason, ", 80% sure") {
		t.Fatalf("in scope = %v because %q, %v", in, reason, err)
	}
}

func TestRouteKeepsTheCurrentTypeWhenUnsure(t *testing.T) {
	pick, reason, _ := routeWith(t, `{"answers":[{"question":"workflow","answer":"ops","sure":false,"reason":"could be either"}]}`)
	if pick != "coding" || reason != "" {
		t.Fatalf("Route = %q %q, want the current type with no reason", pick, reason)
	}
}

func TestRouteRepairsAnUnlistedTypeAndKeepsTheCurrentOneIfItPersists(t *testing.T) {
	pick, _, calls := routeWith(t, `{"answers":[{"question":"workflow","answer":"sysadmin","sure":true,"reason":"servers"}]}`)
	if pick != "coding" {
		t.Fatalf("Route = %q, want the current type", pick)
	}
	if calls < 2 {
		t.Fatalf("calls = %d, want a repair attempt after the unlisted type", calls)
	}
}

func TestRouteSkipsTheClassifierWithOneType(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	models.CompleteFn = func(context.Context, spec.CompleteRequest) (spec.CompleteResponse, error) {
		t.Fatal("the classifier was asked with a single workflow type")
		return spec.CompleteResponse{}, nil
	}
	checker := classifier.NewScopeChecker(scopeConfig("zai/router"), models)
	pick, _, err := checker.Route(t.Context(), "restart nginx", "coding", routeChoices[:1])
	if err != nil || pick != "coding" {
		t.Fatalf("Route = %q, %v", pick, err)
	}
}

// A classifier that is down is replaced by the reviewer, then by the primary
// model, then by what the session runs on.
func TestClassifyingFallsBackToThePrimaryModel(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var asked []string
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		asked = append(asked, req.Model.Key())
		if req.Model.ID != "primary" {
			return spec.CompleteResponse{}, errors.New("connection refused")
		}
		return spec.CompleteResponse{StopReason: "stop", Content: []spec.ContentBlock{{Type: "text", Text: `{"answers":[{"question":"workflow","answer":"ops","sure":true,"reason":"a service"}]}`}}}, nil
	}
	cfg := scopeConfig("zai/classifier")
	cfg.Roles[spec.Reviewer] = []string{"zai/reviewer"}
	cfg.Roles[spec.Primary] = []string{"zai/*", "zai/primary"}
	pick, _, err := classifier.NewScopeChecker(cfg, models).Route(t.Context(), "restart nginx", "coding", routeChoices)
	if err != nil || pick != "ops" || strings.Join(asked, " ") != "zai/classifier zai/reviewer zai/primary" {
		t.Fatalf("pick %q, %v, asked %q", pick, err, asked)
	}
}

// Half the answers are none: what is renamed by them would be half renamed.
func TestAllQuestionsAreAnsweredOrNone(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var failures atomic.Int64
	failures.Store(1)
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		text := req.Messages[0].Content
		if strings.Contains(text, "thing 30 ") && failures.Add(-1) >= 0 {
			return spec.CompleteResponse{}, errors.New("connection refused")
		}
		var answers []string
		for n := 1; strings.Contains(text, fmt.Sprintf("case_%d:", n)); n++ {
			answers = append(answers, fmt.Sprintf(`{"question":"case_%d","answer":"sense_1","sure":true}`, n))
		}
		return scopeTextReply(`{"answers":[` + strings.Join(answers, ",") + `]}`), nil
	}
	var cases []classifier.SenseCase
	for i := range 500 {
		cases = append(cases, classifier.SenseCase{What: fmt.Sprintf("thing %d ", i)})
	}
	ask := func() ([]classifier.SenseRuling, error) {
		return classifier.NewScopeChecker(scopeConfig("zai/small"), models).Senses(t.Context(), "run", []classifier.Sense{{Name: "run"}}, cases)
	}
	if got, err := ask(); err == nil && len(got) != len(cases) {
		t.Fatalf("%d answers", len(got))
	}
	failures.Store(1000)
	if got, err := ask(); err == nil || got != nil || !strings.Contains(err.Error(), "zai/small") {
		t.Fatalf("%d answers, %v", len(got), err)
	}
}

func TestModelsOnlyStrikeOutWhatTheRuleFound(t *testing.T) {
	long := func(s string) bool { return len(s) > 2 }
	items := []string{"a", "three", "four", "b"}
	got, err := classifier.Screen(items, long, func(found []string) ([]bool, error) {
		if strings.Join(found, " ") != "three four" {
			t.Errorf("asked about %q", found)
		}
		return []bool{true, false}, nil
	})
	if err != nil || !slices.Equal(got, []bool{false, false, true, false}) {
		t.Fatalf("%v, %v", got, err)
	}
	if got, err = classifier.Screen(items, long, func([]string) ([]bool, error) { return nil, classifier.ErrNoClassifier }); err == nil || !slices.Equal(got, []bool{false, true, true, false}) {
		t.Fatalf("what the rule found does not stand: %v, %v", got, err)
	}
	if _, err = classifier.Screen(items[:1], long, func([]string) ([]bool, error) { t.Error("asked about nothing"); return nil, nil }); err != nil {
		t.Fatal(err)
	}
}
