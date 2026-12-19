package app

import (
	"fmt"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	metricsTabOverview = iota
	metricsTabTokens
	metricsTabLatency
	metricsTabTools
	metricsTabInsights
	metricsTabCount
)

var metricsTabs = [metricsTabCount]string{
	"1 Overview",
	"2 Tokens & Cache",
	"3 Latency & Context",
	"4 Tools & Reliability",
	"5 Insights (all projects)",
}

const metricsTickEvery = time.Second

type metricsScopeKind int

const (
	scopeAll metricsScopeKind = iota
	scopeSession
	scopeRun
	scopeStored
)

type metricsScope struct {
	kind  metricsScopeKind
	id    string
	label string
}

type metricsTickMsg struct {
	gen int
}

type metricsStoredRunsMsg struct {
	runs []string
	err  error
}

type metricsRunLoadedMsg struct {
	runID     string
	envelopes []metrics.Envelope
	err       error
}

type storedMetrics struct {
	snapshot  metrics.MetricsSnapshot
	envelopes []metrics.Envelope
}

type metricsSection struct {
	title string
	nodes []view.Node
}

const maxCachedRuns = 8

type metricsPage struct {
	source    MetricsSource
	tab       int
	scopes    []metricsScope
	scopeIdx  int
	stored    []string
	storedErr error
	cache     map[string]*storedMetrics
	order     []string
	loading   map[string]bool
	loadErr   map[string]error

	insights        *metrics.Insights
	insightsErr     error
	insightsLoading bool
}

func newMetricsPage(source MetricsSource) *metricsPage {
	return &metricsPage{
		source:  source,
		cache:   map[string]*storedMetrics{},
		loading: map[string]bool{},
		loadErr: map[string]error{},
	}
}

func (p *metricsPage) scopeKey() string {
	if p.scopeIdx < 0 || p.scopeIdx >= len(p.scopes) {
		return ""
	}
	s := p.scopes[p.scopeIdx]
	return fmt.Sprintf("%d:%s", s.kind, s.id)
}

func (p *metricsPage) scope() metricsScope {
	if p.scopeIdx < 0 || p.scopeIdx >= len(p.scopes) {
		return metricsScope{kind: scopeAll, label: "All (Live)"}
	}
	return p.scopes[p.scopeIdx]
}

// rebuildScopes refreshes the scope list from the live session, run and stored
// runs while keeping the selected scope when it still exists.
func (p *metricsPage) rebuildScopes(activeSession, runID string) {
	prev := p.scopeKey()
	scopes := []metricsScope{{kind: scopeAll, label: "All (Live)"}}
	if activeSession != "" {
		scopes = append(scopes, metricsScope{kind: scopeSession, id: activeSession, label: "Session " + activeSession})
	}
	seen := map[string]bool{}
	addRun := func(kind metricsScopeKind, id, label string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		scopes = append(scopes, metricsScope{kind: kind, id: id, label: label})
	}
	if runID != "" {
		addRun(scopeRun, runID, "Run "+runID)
	}
	if p.source != nil {
		for _, id := range p.source.RunIDs() {
			addRun(scopeRun, id, "Run "+id)
		}
	}
	for _, id := range p.stored {
		addRun(scopeStored, id, "Stored "+id)
	}
	p.scopes = scopes
	p.scopeIdx = 0
	for i := range scopes {
		p.scopeIdx = i
		if p.scopeKey() == prev {
			return
		}
	}
	p.scopeIdx = 0
}

func (p *metricsPage) cycleScope() Cmd {
	if len(p.scopes) == 0 {
		return nil
	}
	p.scopeIdx = (p.scopeIdx + 1) % len(p.scopes)
	return p.ensureLoaded()
}

// ensureLoaded starts the async read of the selected stored run when its
// envelopes are not cached yet; live scopes need nothing.
func (p *metricsPage) ensureLoaded() Cmd {
	s := p.scope()
	if s.kind != scopeStored || p.source == nil {
		return nil
	}
	if _, ok := p.cache[s.id]; ok || p.loading[s.id] {
		return nil
	}
	p.loading[s.id] = true
	source, runID := p.source, s.id
	return func() Msg {
		envelopes, err := source.ReadRunMetrics(runID)
		return metricsRunLoadedMsg{runID: runID, envelopes: envelopes, err: err}
	}
}

func (p *metricsPage) loadStoredRuns() Cmd {
	if p.source == nil {
		return nil
	}
	source := p.source
	return func() Msg {
		runs, err := source.StoredRuns()
		return metricsStoredRunsMsg{runs: runs, err: err}
	}
}

func (p *metricsPage) applyStoredRuns(msg metricsStoredRunsMsg) {
	p.stored = msg.runs
	p.storedErr = msg.err
}

func (p *metricsPage) applyRunLoaded(msg metricsRunLoadedMsg) Cmd {
	delete(p.loading, msg.runID)
	if msg.err != nil {
		p.loadErr[msg.runID] = msg.err
		return nil
	}
	delete(p.loadErr, msg.runID)
	p.cache[msg.runID] = &storedMetrics{snapshot: metrics.Replay(msg.envelopes), envelopes: msg.envelopes}
	if at := slices.Index(p.order, msg.runID); at >= 0 {
		p.order = slices.Delete(p.order, at, at+1)
	}
	p.order = append(p.order, msg.runID)
	p.evictCache()
	return nil
}

func (p *metricsPage) evictCache() {
	displayed := ""
	if s := p.scope(); s.kind == scopeStored {
		displayed = s.id
	}
	for i := 0; len(p.cache) > maxCachedRuns && i < len(p.order); {
		id := p.order[i]
		if id == displayed {
			i++
			continue
		}
		delete(p.cache, id)
		p.order = slices.Delete(p.order, i, i+1)
	}
}

func (p *metricsPage) refresh() Cmd {
	p.cache = map[string]*storedMetrics{}
	p.order = nil
	p.loading = map[string]bool{}
	p.loadErr = map[string]error{}
	p.stored = nil
	p.storedErr = nil
	p.insights, p.insightsErr = nil, nil
	if p.tab == metricsTabInsights {
		return Batch(p.loadStoredRuns(), p.loadInsights())
	}
	return p.loadStoredRuns()
}

func (a *App) metricsTickCmd(gen int) Cmd {
	return after(a.ctx, metricsTickEvery, metricsTickMsg{gen: gen})
}

// resolve gathers the snapshot and envelopes of the selected scope. It reports
// a placeholder line when the scope has nothing to show yet.
func (p *metricsPage) resolve() (metrics.MetricsSnapshot, []metrics.Envelope, string) {
	if p.source == nil {
		return metrics.MetricsSnapshot{}, nil, "metrics are not wired into this session"
	}
	s := p.scope()
	switch s.kind {
	case scopeStored:
		if cached, ok := p.cache[s.id]; ok {
			return cached.snapshot, cached.envelopes, ""
		}
		if err, ok := p.loadErr[s.id]; ok {
			return metrics.MetricsSnapshot{}, nil, "could not read run " + s.id + ": " + err.Error()
		}
		return metrics.MetricsSnapshot{}, nil, "loading stored run " + s.id + "…"
	case scopeSession:
		envelopes := p.source.Events(metrics.CallScope{SessionID: s.id})
		snap := metrics.Replay(envelopes)
		if totals, ok := p.source.SessionSnapshot(s.id); ok {
			snap.Totals = totals
		}
		return snap, envelopes, ""
	case scopeRun:
		envelopes := p.source.Events(metrics.CallScope{RunID: s.id})
		snap := metrics.Replay(envelopes)
		if totals, ok := p.source.RunSnapshot(s.id); ok {
			snap.Totals = totals
		}
		return snap, envelopes, ""
	default:
		snap := p.source.Snapshot()
		envelopes := p.source.Events(metrics.CallScope{})
		if snap.Totals.Calls == 0 && len(envelopes) > 0 {
			replayed := metrics.Replay(envelopes)
			replayed.Totals = snap.Totals
			snap = replayed
		}
		return snap, envelopes, ""
	}
}

func (p *metricsPage) overviewSections(snap metrics.MetricsSnapshot, envelopes []metrics.Envelope) []metricsSection {
	t := snap.Totals
	priced := t.Cost.Total > 0 || t.Cost.CacheSavings > 0
	totalTokens := t.PromptTokens + t.CompletionTokens
	failRate := 0.0
	if t.Calls > 0 {
		failRate = float64(t.FailedCalls) / float64(t.Calls)
	}
	kpi := []string{
		fmt.Sprintf("Tokens %s (in %s · out %s · cache read %s)",
			formatTokens(totalTokens), formatTokens(t.UncachedInputTokens), formatTokens(t.CompletionTokens), formatTokens(t.CacheReadTokens)),
		fmt.Sprintf("Cost %s · cache savings %s",
			formatUSD(t.Cost.Total, priced), formatUSD(t.Cost.CacheSavings, priced)),
		fmt.Sprintf("Calls %d · fail rate %s · %.1f tok/s", t.Calls, formatPercent(failRate), t.TokensPerSecond),
		fmt.Sprintf("Cache hit %s · peak context %s", formatPercent(t.CacheHitRatio), formatTokens(t.PeakContextTokens)),
	}
	tokenMix := []barItem{
		{Label: "uncached input", Value: float64(t.UncachedInputTokens)},
		{Label: "cache read", Value: float64(t.CacheReadTokens)},
		{Label: "cache write", Value: float64(t.CacheWriteTokens)},
		{Label: "output", Value: float64(t.CompletionTokens)},
		{Label: "reasoning", Value: float64(t.ReasoningTokens)},
	}
	var modelSection metricsSection
	if priced {
		items := aggregateCounters(snap.Counters, metrics.NameCost, func(a metrics.Attrs) string { return metricModelLabel(a) })
		modelSection = metricsSection{
			title: "Cost by model — endmin.gen_ai.cost",
			nodes: bars(items, func(v float64) string { return formatUSD(v, true) }),
		}
	} else {
		items := aggregateCounters(snap.Counters, metrics.NameTokenUsage, func(a metrics.Attrs) string { return metricModelLabel(a) })
		modelSection = metricsSection{
			title: "Tokens by model — gen_ai.client.token.usage",
			nodes: bars(items, formatTokensFloat),
		}
	}
	return []metricsSection{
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

func (p *metricsPage) tokenSections(snap metrics.MetricsSnapshot) []metricsSection {
	t := snap.Totals
	priced := t.Cost.Total > 0 || t.Cost.CacheSavings > 0
	byModel := aggregateCounters(snap.Counters, metrics.NameTokenUsage, func(a metrics.Attrs) string { return metricModelLabel(a) })
	byStage := aggregateCounters(snap.Counters, metrics.NameTokenUsage, func(a metrics.Attrs) string { return stageLabel(a) })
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
		fmt.Sprintf("tokens %s · cost %s", formatTokens(t.WastedTokens), formatUSD(t.WastedCostUSD, priced)),
	}
	var components, serviceTier metricsSection
	if priced {
		components = metricsSection{
			title: "Cost by component — endmin.gen_ai.cost",
			nodes: bars(aggregateCounters(snap.Counters, metrics.NameCost, func(a metrics.Attrs) string {
				if a.CostComponent == "" {
					return "unknown"
				}
				return a.CostComponent
			}), func(v float64) string { return formatUSD(v, true) }),
		}
		serviceTier = metricsSection{
			title: "Cost by tier — endmin.gen_ai.cost",
			nodes: bars(aggregateCounters(snap.Counters, metrics.NameCost, func(a metrics.Attrs) string {
				if a.ServiceTier == "" {
					return "standard"
				}
				return a.ServiceTier
			}), func(v float64) string { return formatUSD(v, true) }),
		}
	} else {
		components = metricsSection{title: "Cost by component — endmin.gen_ai.cost", nodes: says(formatUSD(0, false))}
		serviceTier = metricsSection{title: "Cost by tier — endmin.gen_ai.cost", nodes: says(formatUSD(0, false))}
	}
	savings := []string{formatUSD(t.Cost.CacheSavings, priced)}
	return []metricsSection{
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

func (p *metricsPage) latencySections(snap metrics.MetricsSnapshot, envelopes []metrics.Envelope) []metricsSection {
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
	return []metricsSection{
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

func (p *metricsPage) toolSections(snap metrics.MetricsSnapshot) []metricsSection {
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
	return []metricsSection{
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
	return formatTokens(int64(v))
}

func formatCountFloat(v float64) string {
	return fmt.Sprintf("%.0f", v)
}

func formatSeconds(v float64) string {
	return formatDuration(time.Duration(v * float64(time.Second)))
}
