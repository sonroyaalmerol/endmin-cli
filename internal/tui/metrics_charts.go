package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/NimbleMarkets/ntcharts/v2/barchart"
	"github.com/NimbleMarkets/ntcharts/v2/canvas/runes"
	"github.com/NimbleMarkets/ntcharts/v2/linechart"
	"github.com/NimbleMarkets/ntcharts/v2/linechart/streamlinechart"
	"github.com/NimbleMarkets/ntcharts/v2/sparkline"

	"github.com/sonroyaalmerol/endmin-cli/internal/metrics"
)

// Chart constructors need a minimum canvas; below it they render a compact
// numeric list instead so zero or tiny sizes never panic.
const (
	chartMinWidth  = 10
	chartMinHeight = 3
	chartMaxBars   = 8
)

// barItem is one labelled bar of a metric breakdown.
type barItem struct {
	Label string
	Value float64
}

func chartStyle(hex string) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex))
}

// formatTokens renders a token count compactly: 950, 1.2k, 3.4M.
func formatTokens(n int64) string {
	if n < 0 {
		n = 0
	}
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	if n < 1_000_000 {
		return trimZero(fmt.Sprintf("%.1fk", float64(n)/1000))
	}
	return trimZero(fmt.Sprintf("%.1fM", float64(n)/1_000_000))
}

// formatDuration renders a duration at human scale: 45ms, 1.2s, 2m5s.
func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Millisecond:
		return fmt.Sprintf("%dµs", d.Microseconds())
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return trimZero(fmt.Sprintf("%.1fs", d.Seconds()))
	default:
		seconds := int(d.Seconds()) % 60
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), seconds)
	}
}

// formatBytes renders a byte count in binary units: 512 B, 4.0 KiB.
func formatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB"}
	value := float64(n) / 1024
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}

// formatPercent renders a 0..1 ratio as a whole percent: 42%.
func formatPercent(ratio float64) string {
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", ratio*100)
}

// formatUSD renders a dollar amount, or says so when no price was known.
func formatUSD(usd float64, priced bool) string {
	if !priced {
		return "n/a (unpriced)"
	}
	if usd < 0.01 && usd > 0 {
		return fmt.Sprintf("$%.4f", usd)
	}
	return fmt.Sprintf("$%.2f", usd)
}

// topBars sorts items by value descending and folds everything past the chart
// limit into a single "other" bar.
func topBars(items []barItem) []barItem {
	out := append([]barItem(nil), items...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			if out[j].Value > out[j-1].Value ||
				(out[j].Value == out[j-1].Value && out[j].Label < out[j-1].Label) {
				out[j], out[j-1] = out[j-1], out[j]
				continue
			}
			break
		}
	}
	if len(out) <= chartMaxBars {
		return out
	}
	rest := out[chartMaxBars-1:]
	var sum float64
	for _, item := range rest {
		sum += item.Value
	}
	out = append(out[:chartMaxBars-1], barItem{Label: "other", Value: sum})
	return out
}

// barChart draws horizontal bars sized to items, or the compact text list when
// the box is too small for a chart.
func barChart(items []barItem, width, height int, format func(float64) string, hex string) string {
	if len(items) == 0 || width < 1 {
		return ""
	}
	items = topBars(items)
	if width < chartMinWidth || height < chartMinHeight {
		return barList(items, width, height, format)
	}
	if height < len(items) {
		height = len(items)
	}
	labelCap := max(width/3, 4)
	labels := make([]string, len(items))
	bars := make([]barchart.BarData, len(items))
	var maxValue float64
	for i, item := range items {
		labels[i] = Fit(item.Label, labelCap)
		bars[i] = barchart.BarData{
			Label:  item.Label,
			Values: []barchart.BarValue{{Name: item.Label, Value: max(item.Value, 0), Style: chartStyle(hex)}},
		}
		maxValue = max(maxValue, item.Value)
	}
	base := chartStyle(hex)
	chart := barchart.New(width, height,
		barchart.WithHorizontalBars(),
		barchart.WithBarGap(0),
		barchart.WithStyles(base, chartStyle(HexText)),
		barchart.WithAxisLabels(labels),
		barchart.WithMaxValue(max(maxValue, 1)*1.25),
		barchart.WithValueLabels(format),
	)
	chart.PushAll(bars)
	chart.Draw()
	return FitBlock(chart.View(), width)
}

// barList is the compact text fallback of a bar breakdown.
func barList(items []barItem, width, height int, format func(float64) string) string {
	items = topBars(items)
	if height > 0 && len(items) > height {
		items = items[:height]
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, Fit(item.Label+" "+format(item.Value), width))
	}
	return strings.Join(lines, "\n")
}

// sparkChart draws a sparkline of values, falling back to a numeric summary
// when the box is too small.
func sparkChart(values []float64, width, height int, format func(float64) string, hex string) string {
	if len(values) == 0 || width < 1 {
		return ""
	}
	if width < chartMinWidth || height < 1 {
		return Fit(sparkSummary(values, format), width)
	}
	chart := sparkline.New(width, height, sparkline.WithStyle(chartStyle(hex)))
	chart.PushAll(values)
	chart.Draw()
	return FitBlock(chart.View(), width)
}

func sparkSummary(values []float64, format func(float64) string) string {
	low, high := values[0], values[0]
	for _, v := range values {
		low = min(low, v)
		high = max(high, v)
	}
	return fmt.Sprintf("%d calls · min %s · max %s · last %s", len(values), format(low), format(high), format(values[len(values)-1]))
}

// lineChart plots per-call samples on a streamlinechart when there is room,
// and degrades to a sparkline for narrow boxes or a single sample.
func lineChart(values []float64, width, height int, format func(float64) string, hex string) string {
	if len(values) == 0 || width < 1 {
		return ""
	}
	if len(values) < 2 || width < 40 || height < chartMinHeight {
		return sparkChart(values, width, max(min(height, 3), 1), format, hex)
	}
	lc := linechart.New(width, height, 0, 1, 0, 1,
		linechart.WithXYSteps(0, 2),
		linechart.WithAutoYRange(),
		linechart.WithYLabelFormatter(func(_ int, v float64) string { return format(v) }),
	)
	chart := streamlinechart.New(width, height,
		streamlinechart.WithStyles(runes.ArcLineStyle, chartStyle(hex)),
		streamlinechart.WithAxesStyles(chartStyle(HexDim), chartStyle(HexMuted)),
		streamlinechart.WithLineChart(&lc),
	)
	for _, v := range values {
		chart.Push(v)
	}
	chart.Draw()
	return FitBlock(chart.View(), width)
}

func sumHistograms(series []metrics.HistogramSeries, name string) metrics.HistogramSummary {
	var out metrics.HistogramSummary
	for _, s := range series {
		if s.Name != name || s.Summary.Count == 0 {
			continue
		}
		if out.Count == 0 || s.Summary.Min < out.Min {
			out.Min = s.Summary.Min
		}
		out.Max = max(out.Max, s.Summary.Max)
		out.Sum += s.Summary.Sum
		out.Count += s.Summary.Count
	}
	return out
}

// histogramSummary renders a metric's min/avg/max across its label sets.
func histogramSummary(series []metrics.HistogramSeries, name string, format func(float64) string) string {
	summary := sumHistograms(series, name)
	if summary.Count == 0 {
		return "no samples"
	}
	avg := summary.Sum / float64(summary.Count)
	return fmt.Sprintf("min %s · avg %s · max %s · %d samples",
		format(summary.Min), format(avg), format(summary.Max), summary.Count)
}

// aggregateCounters sums one counter's series into labelled bars.
func aggregateCounters(series []metrics.CounterSeries, name string, key func(metrics.Attrs) string) []barItem {
	totals := map[string]float64{}
	for _, s := range series {
		if s.Name != name || s.Value <= 0 {
			continue
		}
		label := key(s.Attrs)
		if label == "" {
			label = "unknown"
		}
		totals[label] += s.Value
	}
	items := make([]barItem, 0, len(totals))
	for label, value := range totals {
		items = append(items, barItem{Label: label, Value: value})
	}
	return items
}

// histogramFormatter picks the unit-appropriate formatter for a histogram.
func histogramFormatter(name string) func(float64) string {
	switch name {
	case metrics.NameContextFillRatio:
		return func(v float64) string { return formatPercent(v) }
	case metrics.NameToolResultBytes:
		return func(v float64) string { return formatBytes(int64(v)) }
	case metrics.NameTimePerOutputToken:
		return func(v float64) string { return trimZero(fmt.Sprintf("%.1fms", v*1000)) }
	default:
		return func(v float64) string { return formatDuration(time.Duration(v * float64(time.Second))) }
	}
}
