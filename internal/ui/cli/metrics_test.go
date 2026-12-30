package cli

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestInsightsShowWhyCallsFailedAndWhatReviewsFound(t *testing.T) {
	var out strings.Builder
	err := writeInsights(&out, metrics.Insights{
		Units: 1,
		Tools: []metrics.ToolRow{{Tool: "submit_output", Calls: 5, Errors: 2, Reasons: []metrics.CountRow{{Key: metrics.RefusedUnchecked, Count: 2}}}},
		Events: []metrics.EventRow{
			{Kind: metrics.EventReview, Subject: "pass_approve", Count: 3},
			{Kind: metrics.EventReview, Subject: "pass_changes", Count: 2},
			{Kind: metrics.EventFindings, Subject: "pass_withdrawn", Count: 1},
		},
	})
	must.OK(t, err)
	report := strings.Join(strings.Fields(out.String()), " ")
	if !strings.Contains(report, "submit_output unchecked 2") || !strings.Contains(report, "pass 5 2 0 0 0 1") {
		t.Fatal(out.String())
	}
}

func TestInsightsShowRetryVolumeAndMissingDriftDenominator(t *testing.T) {
	var out strings.Builder
	tally := metrics.Tally{Calls: 477, FailedCalls: 477, Retries: 1431, ScopeDrifts: 98}
	err := writeInsights(&out, metrics.Insights{Units: 1, Models: []metrics.ModelRow{{Model: "limited", Tally: tally}}, ModelStages: []metrics.ModelStageRow{{Model: "limited", Stage: "execute", Tally: tally}}})
	must.OK(t, err)
	report := strings.Join(strings.Fields(out.String()), " ")
	if !strings.Contains(report, "477/477 1431") || !strings.Contains(report, "limited execute 98 0 -") {
		t.Fatal(out.String())
	}
}
