package llm_test

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

var routeChoices = []llm.RouteChoice{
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
	checker := llm.NewScopeChecker(scopeConfig("zai/router"), models)
	pick, reason, err := checker.Route(t.Context(), "restart nginx on staging", "coding", routeChoices)
	if err != nil && pick != "coding" {
		t.Fatalf("Route = %q with error %v; a failed check must keep the current type", pick, err)
	}
	return pick, reason, calls
}

func TestRoutePicksAConfidentType(t *testing.T) {
	pick, reason, _ := routeWith(t, `{"workflow":"ops","confident":true,"reason":"it restarts a service"}`)
	if pick != "ops" || reason != "it restarts a service" {
		t.Fatalf("Route = %q %q, want ops", pick, reason)
	}
}

func TestRouteKeepsTheCurrentTypeWhenUnsure(t *testing.T) {
	pick, reason, _ := routeWith(t, `{"workflow":"ops","confident":false,"reason":"could be either"}`)
	if pick != "coding" || reason != "" {
		t.Fatalf("Route = %q %q, want the current type with no reason", pick, reason)
	}
}

func TestRouteRepairsAnUnlistedTypeAndKeepsTheCurrentOneIfItPersists(t *testing.T) {
	pick, _, calls := routeWith(t, `{"workflow":"sysadmin","confident":true,"reason":"servers"}`)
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
	checker := llm.NewScopeChecker(scopeConfig("zai/router"), models)
	pick, _, err := checker.Route(t.Context(), "restart nginx", "coding", routeChoices[:1])
	if err != nil || pick != "coding" {
		t.Fatalf("Route = %q, %v", pick, err)
	}
}
