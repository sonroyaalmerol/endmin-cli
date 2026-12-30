package workers_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/workers"
)

const (
	plainDiscoverWorkerDescription = "Read-only worker. Models come from the configured worker providers and what the agy CLI lists. Exploration and questions about the source go to the fast quota-checked scout (the first configured worker model with quota), which reads the working tree and inspects Git read-only: no shell, web or files outside the project, so do those yourself. Reviews (staged, or with reviewPaths, or an explicit Antigravity model) go to the best-value listed review model, chosen by the decider when one is configured, else the first model the agy CLI lists; the picker can offer the other listed review models for a scoped tracked diff."
	plainDiscoverModelParamDesc    = "Optional. A model the worker inventory or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a worker model. Review takes an Antigravity model or a worker reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first model the agy CLI lists. An explicit Antigravity model or preferred reviewer makes a standalone call a review."
	plainDiscoverModelChoice       = "Use any configured worker model (provider/id) for exploration; use an Antigravity model id (agy models) or any configured worker model (provider/id) for review."
)

func TestModelTextHidesReviewerWildcards(t *testing.T) {
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Reviewer: {"antigravity/*", "*/*"},
	}}
	must.OK(t, cfg.Validate())
	if got := workers.DiscoverWorkerDescription(cfg).String(); got != plainDiscoverWorkerDescription {
		t.Fatalf("DiscoverWorkerDescription = %q\nwant no wildcard in %q", got, plainDiscoverWorkerDescription)
	}
	if got := workers.DiscoverModelParamDesc(cfg); got != plainDiscoverModelParamDesc {
		t.Fatalf("DiscoverModelParamDesc = %q\nwant no wildcard in %q", got, plainDiscoverModelParamDesc)
	}
	if got := workers.DiscoverModelChoiceText(cfg); got != plainDiscoverModelChoice {
		t.Fatalf("DiscoverModelChoiceText = %q\nwant no wildcard in %q", got, plainDiscoverModelChoice)
	}
}
