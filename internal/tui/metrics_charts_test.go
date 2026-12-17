package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/sonroyaalmerol/endmin-cli/internal/metrics"
)

func assertChartWithinWidth(t *testing.T, name, out string, width int) {
	t.Helper()
	for i, line := range strings.Split(out, "\n") {
		if got := ansi.StringWidth(line); got > width {
			t.Fatalf("%s line %d is %d columns, want <= %d: %q", name, i+1, got, width, line)
		}
	}
}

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

func TestMetricsChartsSurviveZeroAndTinySizes(t *testing.T) {
	items := []barItem{{Label: "input", Value: 800}, {Label: "output", Value: 400}}
	values := []float64{1, 3, 2, 5}
	format := formatTokensFloat
	for _, size := range []struct{ w, h int }{{0, 0}, {5, 1}, {10, 1}, {40, 20}, {60, 30}, {120, 40}} {
		bar := barChart(items, size.w, size.h, format, HexAccent)
		assertChartWithinWidth(t, "barChart", bar, max(size.w, 0))
		line := lineChart(values, size.w, size.h, format, HexAccent)
		assertChartWithinWidth(t, "lineChart", line, max(size.w, 0))
		spark := sparkChart(values, size.w, size.h, format, HexAccent)
		assertChartWithinWidth(t, "sparkChart", spark, max(size.w, 0))
	}
}

func TestMetricsChartsHandleEmptyAndSinglePointSeries(t *testing.T) {
	if got := barChart(nil, 60, 6, formatTokensFloat, HexAccent); got != "" {
		t.Fatalf("barChart with no items = %q, want empty", got)
	}
	if got := lineChart(nil, 80, 6, formatTokensFloat, HexAccent); got != "" {
		t.Fatalf("lineChart with no values = %q, want empty", got)
	}
	// A single point has no line to draw, so it degrades to a sparkline bar.
	single := lineChart([]float64{42}, 80, 6, formatTokensFloat, HexAccent)
	if stripped(single) == "" {
		t.Fatal("single-point lineChart rendered nothing")
	}
	if strings.Contains(stripped(single), "│") {
		t.Fatalf("single-point lineChart drew chart axes: %q", stripped(single))
	}
}

func TestLineChartDegradesToSparklineBelowFortyColumns(t *testing.T) {
	values := []float64{1, 2, 3, 4, 5}
	narrow := stripped(lineChart(values, 39, 6, formatSeconds, HexAccent))
	wide := stripped(lineChart(values, 40, 6, formatSeconds, HexAccent))
	if strings.Contains(narrow, "│") {
		t.Fatalf("39-column lineChart rendered chart axes: %q", narrow)
	}
	if !strings.Contains(wide, "│") {
		t.Fatalf("40-column lineChart did not render chart axes: %q", wide)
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
