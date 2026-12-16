package llm_test

import (
	"context"
	"errors"
	"strings"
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
		return spec.CompleteResponse{StopReason: "stop", Content: []spec.ContentBlock{{Type: "text", Text: `{"workflow":"ops","confident":true,"reason":"a service"}`}}}, nil
	}
	cfg := scopeConfig("zai/classifier")
	cfg.Roles[spec.Reviewer] = []string{"zai/reviewer"}
	cfg.Roles[spec.Primary] = []string{"zai/*", "zai/primary"}
	pick, _, err := llm.NewScopeChecker(cfg, models).Route(t.Context(), "restart nginx", "coding", routeChoices)
	if err != nil || pick != "ops" || strings.Join(asked, " ") != "zai/classifier zai/reviewer zai/primary" {
		t.Fatalf("pick %q, %v, asked %q", pick, err, asked)
	}
}
