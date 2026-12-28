// Package dashboard renders model usage, cost and reliability metrics.
package dashboard

import (
	"fmt"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

type Tab int

const (
	Overview Tab = iota
	TokenUsage
	Latency
	Tools
	Insights
	Context
	Trace
	Count
)

var Tabs = [Count]string{
	"1 Overview",
	"2 Tokens & Cache",
	"3 Latency & Context",
	"4 Tools & Reliability",
	"5 Insights (all projects)",
	"6 Context",
	"7 Trace",
}

type section struct {
	title string
	nodes []view.Node
}

func Blocks(tab Tab, snap metrics.MetricsSnapshot, envelopes []metrics.Envelope) []view.Node {
	var sections []section
	switch tab {
	case Context:
		sections = contextSections(snap.Totals, envelopes)
	case Trace:
		sections = traceSections(envelopes)
	case TokenUsage:
		sections = tokenSections(snap)
	case Latency:
		sections = latencySections(snap, envelopes)
	case Tools:
		sections = toolSections(snap)
	default:
		sections = overviewSections(snap, envelopes)
	}
	return blocks(sections)
}

func blocks(sections []section) []view.Node {
	out := make([]view.Node, 0, len(sections))
	for _, section := range sections {
		out = append(out, view.Node{Kind: view.Block, Label: section.title, Children: section.nodes})
	}
	return out
}

func overviewSections(snap metrics.MetricsSnapshot, envelopes []metrics.Envelope) []section {
	t := snap.Totals
	priced := t.Cost.Total > 0 || t.Cost.CacheSavings > 0
	totalTokens := t.PromptTokens + t.CompletionTokens
	failRate := 0.0
	if t.Calls > 0 {
		failRate = float64(t.FailedCalls) / float64(t.Calls)
	}
	kpi := []string{
		fmt.Sprintf("Tokens %s (in %s · out %s · cache read %s)",
			Tokens(totalTokens), Tokens(t.UncachedInputTokens), Tokens(t.CompletionTokens), Tokens(t.CacheReadTokens)),
		fmt.Sprintf("Cost %s · cache savings %s",
			formatUSD(t.Cost.Total, priced), formatUSD(t.Cost.CacheSavings, priced)),
		fmt.Sprintf("Calls %d · fail rate %s · %.1f tok/s", t.Calls, formatPercent(failRate), t.TokensPerSecond),
		fmt.Sprintf("Cache hit %s · peak context %s", formatPercent(t.CacheHitRatio), Tokens(t.PeakContextTokens)),
	}
	tokenMix := []barItem{
		{Label: "uncached input", Value: float64(t.UncachedInputTokens)},
		{Label: "cache read", Value: float64(t.CacheReadTokens)},
		{Label: "cache write", Value: float64(t.CacheWriteTokens)},
		{Label: "output", Value: float64(t.CompletionTokens)},
		{Label: "reasoning", Value: float64(t.ReasoningTokens)},
	}
	var modelSection section
	if priced {
		items := aggregateCounters(snap.Counters, metrics.NameCost, metricModelLabel)
		modelSection = section{
			title: "Cost by model — endmin.gen_ai.cost",
			nodes: bars(items, func(v float64) string { return formatUSD(v, true) }),
		}
	} else {
		items := aggregateCounters(snap.Counters, metrics.NameTokenUsage, metricModelLabel)
		modelSection = section{
			title: "Tokens by model — gen_ai.client.token.usage",
			nodes: bars(items, formatTokensFloat),
		}
	}
	return []section{
		{title: "Overview", nodes: says(kpi...)},
		{
			title: "Token mix — gen_ai.client.token.usage",
			nodes: bars(tokenMix, formatTokensFloat),
		},
		modelSection,
		{
			title: "Per-call token volume",
			nodes: spark(callVolumeSeries(envelopes), formatTokensFloat),
		},
	}
}

func tokenSections(snap metrics.MetricsSnapshot) []section {
	t := snap.Totals
	priced := t.Cost.Total > 0 || t.Cost.CacheSavings > 0
	byModel := aggregateCounters(snap.Counters, metrics.NameTokenUsage, metricModelLabel)
	byStage := aggregateCounters(snap.Counters, metrics.NameTokenUsage, stageLabel)
	tiers := []barItem{
		{Label: "cache_read", Value: float64(t.CacheReadTokens)},
		{Label: "cache_write_5m", Value: float64(t.CacheWrite5mTokens)},
		{Label: "cache_write_1h", Value: float64(t.CacheWrite1hTokens)},
		{Label: "uncached", Value: float64(t.UncachedInputTokens)},
	}
	transitions := aggregateCounters(snap.Counters, metrics.NameCacheTransitions, func(a metrics.Attrs) string {
		if a.CacheTransition == "" {
			return "unknown"
		}
		return a.CacheTransition
	})
	wasted := []string{
		fmt.Sprintf("tokens %s · cost %s", Tokens(t.WastedTokens), formatUSD(t.WastedCostUSD, priced)),
	}
	var components, serviceTier section
	if priced {
		components = section{
			title: "Cost by component — endmin.gen_ai.cost",
			nodes: bars(aggregateCounters(snap.Counters, metrics.NameCost, func(a metrics.Attrs) string {
				if a.CostComponent == "" {
					return "unknown"
				}
				return a.CostComponent
			}), func(v float64) string { return formatUSD(v, true) }),
		}
		serviceTier = section{
			title: "Cost by tier — endmin.gen_ai.cost",
			nodes: bars(aggregateCounters(snap.Counters, metrics.NameCost, func(a metrics.Attrs) string {
				if a.ServiceTier == "" {
					return "standard"
				}
				return a.ServiceTier
			}), func(v float64) string { return formatUSD(v, true) }),
		}
	} else {
		components = section{title: "Cost by component — endmin.gen_ai.cost", nodes: says(formatUSD(0, false))}
		serviceTier = section{title: "Cost by tier — endmin.gen_ai.cost", nodes: says(formatUSD(0, false))}
	}
	savings := []string{formatUSD(t.Cost.CacheSavings, priced)}
	return []section{
		{
			title: "Tokens by model — gen_ai.client.token.usage",
			nodes: bars(byModel, formatTokensFloat),
		},
		{
			title: "Tokens by stage — gen_ai.client.token.usage",
			nodes: bars(byStage, formatTokensFloat),
		},
		{
			title: "Cache tiers",
			nodes: bars(tiers, formatTokensFloat),
		},
		{
			title: "Cache transitions — endmin.gen_ai.cache.transitions",
			nodes: bars(transitions, formatCountFloat),
		},
		{title: "Wasted — endmin.gen_ai.wasted_tokens", nodes: says(wasted...)},
		components,
		serviceTier,
		{title: "Cache savings — endmin.gen_ai.cost.cache_savings", nodes: says(savings...)},
	}
}

func latencySections(snap metrics.MetricsSnapshot, envelopes []metrics.Envelope) []section {
	samples := metrics.ExtractCallSamples(envelopes)
	fill := make([]float64, 0, len(samples))
	ttft := make([]float64, 0, len(samples))
	durations := make([]float64, 0, len(samples))
	for _, s := range samples {
		fill = append(fill, s.ContextFillRatio)
		if s.TTFT > 0 {
			ttft = append(ttft, s.TTFT.Seconds())
		}
		durations = append(durations, s.Duration.Seconds())
	}
	compactions := aggregateCounters(snap.Counters, metrics.NameCompactions, func(a metrics.Attrs) string {
		if a.CompactionTrigger == "" {
			return "unknown"
		}
		return a.CompactionTrigger
	})
	saved := aggregateCounters(snap.Counters, metrics.NameCompactionTokens, func(a metrics.Attrs) string {
		if a.CompactionTrigger == "" {
			return "unknown"
		}
		return a.CompactionTrigger
	})
	return []section{
		{
			title: "Context fill — endmin.gen_ai.context.fill_ratio",
			nodes: append(
				spark(fill, func(v float64) string { return formatPercent(v) }),
				says(histogramSummary(snap.Histograms, metrics.NameContextFillRatio, histogramFormatter(metrics.NameContextFillRatio)))...),
		},
		{
			title: "Time to first token — gen_ai.server.time_to_first_token",
			nodes: append(
				spark(ttft, formatSeconds),
				says(histogramSummary(snap.Histograms, metrics.NameTimeToFirstToken, histogramFormatter(metrics.NameTimeToFirstToken)))...),
		},
		{
			title: "Call duration — gen_ai.client.operation.duration",
			nodes: append(
				spark(durations, formatSeconds),
				says(histogramSummary(snap.Histograms, metrics.NameOperationDuration, histogramFormatter(metrics.NameOperationDuration)))...),
		},
		{
			title: "Time per output token — gen_ai.server.time_per_output_token",
			nodes: says(histogramSummary(snap.Histograms, metrics.NameTimePerOutputToken, histogramFormatter(metrics.NameTimePerOutputToken))),
		},
		{
			title: "Compactions — endmin.gen_ai.compactions",
			nodes: bars(compactions, formatCountFloat),
		},
		{
			title: "Compaction tokens saved — endmin.gen_ai.compaction.tokens_saved",
			nodes: bars(saved, formatTokensFloat),
		},
	}
}

func toolSections(snap metrics.MetricsSnapshot) []section {
	t := snap.Totals
	statuses := aggregateCounters(snap.Counters, metrics.NameToolCalls, func(a metrics.Attrs) string {
		if a.ToolStatus == "" {
			return "ok"
		}
		return a.ToolStatus
	})
	retries := aggregateCounters(snap.Counters, metrics.NameRetries, func(a metrics.Attrs) string {
		if a.RetryReason == "" {
			return "unknown"
		}
		return a.RetryReason
	})
	failovers := aggregateCounters(snap.Counters, metrics.NameFailovers, func(a metrics.Attrs) string {
		label := metricModelLabel(a)
		if a.RetryReason != "" {
			label += " (" + a.RetryReason + ")"
		}
		return label
	})
	return []section{
		{
			title: "Tool calls — endmin.gen_ai.tool_calls",
			nodes: bars(statuses, formatCountFloat),
		},
		{
			title: "Tool duration — endmin.gen_ai.tool_duration",
			nodes: says(histogramSummary(snap.Histograms, metrics.NameToolDuration, histogramFormatter(metrics.NameToolDuration))),
		},
		{
			title: "Tool result bytes — endmin.gen_ai.tool_result_bytes",
			nodes: says(histogramSummary(snap.Histograms, metrics.NameToolResultBytes, histogramFormatter(metrics.NameToolResultBytes))),
		},
		{
			title: "Turns — endmin.gen_ai.turns",
			nodes: says(fmt.Sprintf("%d turns", t.Turns)),
		},
		{
			title: "Retries — endmin.gen_ai.retries",
			nodes: bars(retries, formatCountFloat),
		},
		{
			title: "Retry wait — endmin.gen_ai.retry.wait_duration",
			nodes: says(histogramSummary(snap.Histograms, metrics.NameRetryWaitDuration, histogramFormatter(metrics.NameRetryWaitDuration))),
		},
		{
			title: "Failovers — endmin.gen_ai.failovers",
			nodes: bars(failovers, formatCountFloat),
		},
	}
}

func callVolumeSeries(envelopes []metrics.Envelope) []float64 {
	samples := metrics.ExtractCallSamples(envelopes)
	out := make([]float64, 0, len(samples))
	for _, s := range samples {
		out = append(out, float64(s.PromptTokens+s.CompletionTokens))
	}
	return out
}

func metricModelLabel(a metrics.Attrs) string {
	if a.RequestModel == "" {
		return "unknown"
	}
	return a.RequestModel
}

func stageLabel(a metrics.Attrs) string {
	if a.Stage == "" {
		return "default"
	}
	return a.Stage
}

func formatTokensFloat(v float64) string {
	return Tokens(int64(v))
}

func formatCountFloat(v float64) string {
	return fmt.Sprintf("%.0f", v)
}

func formatSeconds(v float64) string {
	return Duration(time.Duration(v * float64(time.Second)))
}
