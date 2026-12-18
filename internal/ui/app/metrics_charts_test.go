package app

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestFormatTokenDurationBytesAndUSD(t *testing.T) {
	if got := formatTokens(1_200); got != "1.2k" {
		t.Fatalf("formatTokens(1200) = %q, want 1.2k", got)
	}
	if got := formatTokens(3_400_000); got != "3.4M" {
		t.Fatalf("formatTokens(3.4M) = %q, want 3.4M", got)
	}
	if got := formatBytes(4096); got != "4.0 KiB" {
		t.Fatalf("formatBytes(4096) = %q, want 4.0 KiB", got)
	}
	if got := formatUSD(1.25, false); got != "n/a (unpriced)" {
		t.Fatalf("formatUSD unpriced = %q, want n/a (unpriced)", got)
	}
	if got := formatUSD(1.25, true); got != "$1.25" {
		t.Fatalf("formatUSD priced = %q, want $1.25", got)
	}
}

func TestHistogramSummaryReportsMinAvgMax(t *testing.T) {
	series := []metrics.HistogramSeries{
		{Name: "m", Summary: metrics.HistogramSummary{Count: 1, Sum: 2, Min: 2, Max: 2}},
		{Name: "m", Summary: metrics.HistogramSummary{Count: 1, Sum: 6, Min: 6, Max: 6}},
	}
	got := histogramSummary(series, "m", formatSeconds)
	want := "min 2s · avg 4s · max 6s · 2 samples"
	if got != want {
		t.Fatalf("histogramSummary = %q, want %q", got, want)
	}
	if got := histogramSummary(nil, "m", formatSeconds); got != "no samples" {
		t.Fatalf("histogramSummary with no series = %q, want no samples", got)
	}
}
