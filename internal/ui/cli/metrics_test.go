package cli

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestInsightsShowRetryVolumeAndMissingDriftDenominator(t *testing.T) {
	var out strings.Builder
	tally := metrics.Tally{Calls: 477, FailedCalls: 477, Retries: 1431, ScopeDrifts: 98}
	err := writeInsights(&out, metrics.Insights{Units: 1, Models: []metrics.ModelRow{{Model: "limited", Tally: tally}}, ModelStages: []metrics.ModelStageRow{{Model: "limited", Stage: "execute", Tally: tally}}})
	if err != nil {
		t.Fatal(err)
	}
	report := strings.Join(strings.Fields(out.String()), " ")
	if !strings.Contains(report, "477/477 1431") || !strings.Contains(report, "limited execute 98 0 -") {
		t.Fatal(out.String())
	}
}
