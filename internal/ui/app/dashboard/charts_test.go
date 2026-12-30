package dashboard

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestFormatTokenDurationBytesAndUSD(t *testing.T) {
	must.Equal(t, Tokens(1_200), "1.2k")
	must.Equal(t, Tokens(3_400_000), "3.4M")
	must.Equal(t, formatBytes(4096), "4.0 KiB")
	must.Equal(t, formatUSD(1.25, false), "n/a (unpriced)")
	must.Equal(t, formatUSD(1.25, true), "$1.25")
}

func TestHistogramSummaryReportsMinAvgMax(t *testing.T) {
	series := []metrics.HistogramSeries{
		{Name: "m", Summary: metrics.HistogramSummary{Count: 1, Sum: 2, Min: 2, Max: 2}},
		{Name: "m", Summary: metrics.HistogramSummary{Count: 1, Sum: 6, Min: 6, Max: 6}},
	}
	got := histogramSummary(series, "m", formatSeconds)
	want := "min 2s · avg 4s · max 6s · 2 samples"
	must.Equal(t, got, want)
	must.Equal(t, histogramSummary(nil, "m", formatSeconds), "no samples")
}
