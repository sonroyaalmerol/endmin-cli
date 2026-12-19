package dashboard

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const chartMaxBars = 8

// barItem is one labelled bar of a metric breakdown.
type barItem struct {
	Label string
	Value float64
}

// Tokens renders a token count compactly: 950, 1.2k, 3.4M.
func Tokens(n int64) string {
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

// Duration renders a duration at human scale: 45ms, 1.2s, 2m5s.
func Duration(d time.Duration) string {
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
		return func(v float64) string { return Duration(time.Duration(v * float64(time.Second))) }
	}
}

func trimZero(s string) string { return strings.Replace(s, ".0", "", 1) }
func says(lines ...string) []view.Node {
	out := make([]view.Node, len(lines))
	for i, line := range lines {
		out[i] = view.Node{Kind: view.Text, Tone: view.Plain, Text: line}
	}
	return out
}

func bars(items []barItem, format func(float64) string) []view.Node {
	if len(items) == 0 {
		return []view.Node{{Kind: view.Text, Tone: view.Muted, Text: "no data"}}
	}
	node := view.Node{Kind: view.Chart}
	for _, item := range topBars(items) {
		node.Points = append(node.Points, view.Point{Label: item.Label, Value: item.Value, Text: format(item.Value)})
	}
	return []view.Node{node}
}

// maxSpark is how many of the last calls a line of them shows.
const maxSpark = 200

func spark(values []float64, format func(float64) string) []view.Node {
	if len(values) == 0 {
		return []view.Node{{Kind: view.Text, Tone: view.Muted, Text: "no data"}}
	}
	node := view.Node{Kind: view.Spark}
	for _, value := range values[max(len(values)-maxSpark, 0):] {
		node.Points = append(node.Points, view.Point{Value: value, Text: format(value)})
	}
	return []view.Node{node}
}

// Quantity writes a count short: 950, 12.5k, 3.2M.
func Quantity(n float64) string {
	switch {
	case n >= 1e9:
		return trimZero(fmt.Sprintf("%.1f", n/1e9)) + "B"
	case n >= 1e6:
		return trimZero(fmt.Sprintf("%.1f", n/1e6)) + "M"
	case n >= 1e4:
		return trimZero(fmt.Sprintf("%.1f", n/1e3)) + "k"
	}
	return fmt.Sprintf("%.0f", math.Round(n))
}
