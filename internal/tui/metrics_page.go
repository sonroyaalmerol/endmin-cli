package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/metrics"
)

const (
	metricsTabOverview = iota
	metricsTabTokens
	metricsTabLatency
	metricsTabTools
	metricsTabCount
)

var metricsTabs = [metricsTabCount]string{
	"1 Overview",
	"2 Tokens & Cache",
	"3 Latency & Context",
	"4 Tools & Reliability",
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
	lines []string
}

type metricsPage struct {
	source    MetricsSource
	tab       int
	scopes    []metricsScope
	scopeIdx  int
	scroll    int
	stored    []string
	storedErr error
	cache     map[string]*storedMetrics
	loading   map[string]bool
	loadErr   map[string]error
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

func (p *metricsPage) cycleScope() tea.Cmd {
	if len(p.scopes) == 0 {
		return nil
	}
	p.scopeIdx = (p.scopeIdx + 1) % len(p.scopes)
	p.scroll = 0
	return p.ensureLoaded()
}

// ensureLoaded starts the async read of the selected stored run when its
// envelopes are not cached yet; live scopes need nothing.
func (p *metricsPage) ensureLoaded() tea.Cmd {
	s := p.scope()
	if s.kind != scopeStored || p.source == nil {
		return nil
	}
	if _, ok := p.cache[s.id]; ok || p.loading[s.id] {
		return nil
	}
	p.loading[s.id] = true
	source, runID := p.source, s.id
	return func() tea.Msg {
		envelopes, err := source.ReadRunMetrics(runID)
		return metricsRunLoadedMsg{runID: runID, envelopes: envelopes, err: err}
	}
}

func (p *metricsPage) loadStoredRuns() tea.Cmd {
	if p.source == nil {
		return nil
	}
	source := p.source
	return func() tea.Msg {
		runs, err := source.StoredRuns()
		return metricsStoredRunsMsg{runs: runs, err: err}
	}
}

func (p *metricsPage) applyStoredRuns(msg metricsStoredRunsMsg) {
	p.stored = msg.runs
	p.storedErr = msg.err
}

func (p *metricsPage) applyRunLoaded(msg metricsRunLoadedMsg) tea.Cmd {
	delete(p.loading, msg.runID)
	if msg.err != nil {
		p.loadErr[msg.runID] = msg.err
		return nil
	}
	delete(p.loadErr, msg.runID)
	p.cache[msg.runID] = &storedMetrics{snapshot: metrics.Replay(msg.envelopes), envelopes: msg.envelopes}
	return nil
}

func (p *metricsPage) refresh() tea.Cmd {
	p.cache = map[string]*storedMetrics{}
	p.loading = map[string]bool{}
	p.loadErr = map[string]error{}
	p.stored = nil
	p.storedErr = nil
	return p.loadStoredRuns()
}

func metricsTickCmd(gen int) tea.Cmd {
	return tea.Tick(metricsTickEvery, func(time.Time) tea.Msg { return metricsTickMsg{gen: gen} })
}

// handleKey routes one key to the page. closed reports that the user asked to
// leave the page.
func (p *metricsPage) handleKey(msg tea.KeyPressMsg) (cmd tea.Cmd, closed bool) {
	switch msg.String() {
	case "1":
		p.tab = metricsTabOverview
	case "2":
		p.tab = metricsTabTokens
	case "3":
		p.tab = metricsTabLatency
	case "4":
		p.tab = metricsTabTools
	case "tab", "right", "l":
		p.tab = (p.tab + 1) % metricsTabCount
	case "shift+tab", "left", "h":
		p.tab = (p.tab + metricsTabCount - 1) % metricsTabCount
	case "up", "k":
		p.scrollBy(-1)
	case "down", "j":
		p.scrollBy(1)
	case "pgup":
		p.scrollBy(-10)
	case "pgdown":
		p.scrollBy(10)
	case "s":
		return p.cycleScope(), false
	case "r":
		return p.refresh(), false
	case "esc", "q", "alt+m":
		return nil, true
	}
	return nil, false
}

func (p *metricsPage) scrollBy(delta int) {
	p.scroll = max(p.scroll+delta, 0)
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

// Render draws the page at the terminal size, fitting within width and height.
func (p *metricsPage) Render(width, height int) string {
	w := max(WidthOr(width), MinWidth)
	h := max(height, 1)
	header := p.headerLines(w)
	footer := Hints(w, " · ", "1-4 tabs", "tab next", "s scope", "r refresh", "↑↓ scroll", "esc close")
	bodyH := max(h-len(header)-2, 1)

	snap, envelopes, placeholder := p.resolve()
	var body []string
	if placeholder != "" {
		body = []string{Clip(chartStyle(HexMuted).Render(placeholder), w)}
	} else if snap.Totals.Calls == 0 && len(envelopes) == 0 {
		body = []string{Clip(chartStyle(HexMuted).Render("no calls recorded yet for this scope"), w)}
	} else {
		body = p.bodyLines(snap, envelopes, w, w < CompactWidth)
	}
	if p.storedErr != nil {
		note := Clip(chartStyle(HexYellow).Render("stored runs unavailable: "+p.storedErr.Error()), w)
		body = append([]string{note}, body...)
	}
	maxScroll := max(len(body)-bodyH, 0)
	p.scroll = clamp(p.scroll, 0, maxScroll)

	lines := make([]string, 0, h)
	lines = append(lines, header...)
	for i := 0; i < bodyH; i++ {
		if idx := p.scroll + i; idx < len(body) {
			lines = append(lines, Fit(body[idx], w))
		} else {
			lines = append(lines, "")
		}
	}
	lines = append(lines, "", Fit(chartStyle(HexDim).Render(footer), w))
	return strings.Join(lines, "\n")
}

func (p *metricsPage) headerLines(width int) []string {
	title := chartStyle(HexAccent).Bold(true).Render("Token & cost metrics")
	badge := chartStyle(HexMuted).Render("[" + p.scope().label + "]")
	tabs := make([]string, metricsTabCount)
	for i, name := range metricsTabs {
		if i == p.tab {
			tabs[i] = chartStyle(HexAccent).Bold(true).Render(name)
		} else {
			tabs[i] = chartStyle(HexDim).Render(name)
		}
	}
	return []string{
		Columns(title, badge, width),
		Hints(width, " · ", tabs...),
	}
}

func (p *metricsPage) bodyLines(snap metrics.MetricsSnapshot, envelopes []metrics.Envelope, width int, compact bool) []string {
	// Charts must be built at the width of the column they land in, so a
	// two-column layout halves the width before the sections are rendered.
	contentW := width
	if width >= 100 && !compact {
		contentW = max((width-ColumnGap)/2, 1)
	}
	var sections []metricsSection
	switch p.tab {
	case metricsTabTokens:
		sections = p.tokenSections(snap, contentW, compact)
	case metricsTabLatency:
		sections = p.latencySections(snap, envelopes, contentW, compact)
	case metricsTabTools:
		sections = p.toolSections(snap, contentW, compact)
	default:
		sections = p.overviewSections(snap, envelopes, contentW, compact)
	}
	return layoutMetricsSections(sections, width)
}

func layoutMetricsSections(sections []metricsSection, width int) []string {
	if width >= 100 && len(sections) > 1 {
		colW := (width - ColumnGap) / 2
		half := (len(sections) + 1) / 2
		left := renderMetricsColumn(sections[:half], colW)
		right := renderMetricsColumn(sections[half:], colW)
		rows := max(len(left), len(right))
		out := make([]string, 0, rows)
		gap := strings.Repeat(" ", ColumnGap)
		for i := range rows {
			l, r := "", ""
			if i < len(left) {
				l = left[i]
			}
			if i < len(right) {
				r = right[i]
			}
			out = append(out, Fit(l, colW)+gap+Fit(r, colW))
		}
		return out
	}
	return renderMetricsColumn(sections, width)
}

func renderMetricsColumn(sections []metricsSection, width int) []string {
	var out []string
	for i, section := range sections {
		if i > 0 {
			out = append(out, "")
		}
		out = append(out, Clip(chartStyle(HexAccent).Render(section.title), width))
		for _, line := range section.lines {
			for _, row := range strings.Split(line, "\n") {
				out = append(out, Fit(row, width))
			}
		}
	}
	return out
}

func (p *metricsPage) overviewSections(snap metrics.MetricsSnapshot, envelopes []metrics.Envelope, width int, compact bool) []metricsSection {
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
	mixHeight := max(min(len(tokenMix)+1, max(width/3, 4)), chartMinHeight)
	var modelSection metricsSection
	if priced {
		items := aggregateCounters(snap.Counters, metrics.NameCost, func(a metrics.Attrs) string { return metricModelLabel(a) })
		modelSection = metricsSection{
			title: "Cost by model — endmin.gen_ai.cost",
			lines: metricsBarLines(items, width, mixHeight, compact, func(v float64) string { return formatUSD(v, true) }, HexGreen),
		}
	} else {
		items := aggregateCounters(snap.Counters, metrics.NameTokenUsage, func(a metrics.Attrs) string { return metricModelLabel(a) })
		modelSection = metricsSection{
			title: "Tokens by model — gen_ai.client.token.usage",
			lines: metricsBarLines(items, width, mixHeight, compact, formatTokensFloat, HexBlue),
		}
	}
	return []metricsSection{
		{title: "Overview", lines: kpi},
		{
			title: "Token mix — gen_ai.client.token.usage",
			lines: metricsBarLines(tokenMix, width, mixHeight, compact, formatTokensFloat, HexAccent),
		},
		modelSection,
		{
			title: "Per-call token volume",
			lines: metricsLineLines(callVolumeSeries(envelopes), width, compact, formatTokensFloat, HexAccent),
		},
	}
}

func (p *metricsPage) tokenSections(snap metrics.MetricsSnapshot, width int, compact bool) []metricsSection {
	t := snap.Totals
	priced := t.Cost.Total > 0 || t.Cost.CacheSavings > 0
	bars := max(min(width/3, chartMaxBars+1), chartMinHeight)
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
			lines: metricsBarLines(aggregateCounters(snap.Counters, metrics.NameCost, func(a metrics.Attrs) string {
				if a.CostComponent == "" {
					return "unknown"
				}
				return a.CostComponent
			}), width, bars, compact, func(v float64) string { return formatUSD(v, true) }, HexGreen),
		}
		serviceTier = metricsSection{
			title: "Cost by tier — endmin.gen_ai.cost",
			lines: metricsBarLines(aggregateCounters(snap.Counters, metrics.NameCost, func(a metrics.Attrs) string {
				if a.ServiceTier == "" {
					return "standard"
				}
				return a.ServiceTier
			}), width, bars, compact, func(v float64) string { return formatUSD(v, true) }, HexBlue),
		}
	} else {
		components = metricsSection{title: "Cost by component — endmin.gen_ai.cost", lines: []string{formatUSD(0, false)}}
		serviceTier = metricsSection{title: "Cost by tier — endmin.gen_ai.cost", lines: []string{formatUSD(0, false)}}
	}
	savings := []string{formatUSD(t.Cost.CacheSavings, priced)}
	return []metricsSection{
		{
			title: "Tokens by model — gen_ai.client.token.usage",
			lines: metricsBarLines(byModel, width, bars, compact, formatTokensFloat, HexBlue),
		},
		{
			title: "Tokens by stage — gen_ai.client.token.usage",
			lines: metricsBarLines(byStage, width, bars, compact, formatTokensFloat, HexAccent),
		},
		{
			title: "Cache tiers",
			lines: metricsBarLines(tiers, width, bars, compact, formatTokensFloat, HexAccent),
		},
		{
			title: "Cache transitions — endmin.gen_ai.cache.transitions",
			lines: metricsBarLines(transitions, width, bars, compact, formatCountFloat, HexYellow),
		},
		{title: "Wasted — endmin.gen_ai.wasted_tokens", lines: wasted},
		components,
		serviceTier,
		{title: "Cache savings — endmin.gen_ai.cost.cache_savings", lines: savings},
	}
}

func (p *metricsPage) latencySections(snap metrics.MetricsSnapshot, envelopes []metrics.Envelope, width int, compact bool) []metricsSection {
	samples := metrics.ExtractCallSamples(envelopes)
	bars := max(min(width/3, chartMaxBars+1), chartMinHeight)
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
			lines: append(
				metricsLineLines(fill, width, compact, func(v float64) string { return formatPercent(v) }, HexAccent),
				histogramSummary(snap.Histograms, metrics.NameContextFillRatio, histogramFormatter(metrics.NameContextFillRatio))),
		},
		{
			title: "Time to first token — gen_ai.server.time_to_first_token",
			lines: append(
				metricsLineLines(ttft, width, compact, formatSeconds, HexBlue),
				histogramSummary(snap.Histograms, metrics.NameTimeToFirstToken, histogramFormatter(metrics.NameTimeToFirstToken))),
		},
		{
			title: "Call duration — gen_ai.client.operation.duration",
			lines: append(
				metricsLineLines(durations, width, compact, formatSeconds, HexGreen),
				histogramSummary(snap.Histograms, metrics.NameOperationDuration, histogramFormatter(metrics.NameOperationDuration))),
		},
		{
			title: "Time per output token — gen_ai.server.time_per_output_token",
			lines: []string{histogramSummary(snap.Histograms, metrics.NameTimePerOutputToken, histogramFormatter(metrics.NameTimePerOutputToken))},
		},
		{
			title: "Compactions — endmin.gen_ai.compactions",
			lines: metricsBarLines(compactions, width, bars, compact, formatCountFloat, HexYellow),
		},
		{
			title: "Compaction tokens saved — endmin.gen_ai.compaction.tokens_saved",
			lines: metricsBarLines(saved, width, bars, compact, formatTokensFloat, HexGreen),
		},
	}
}

func (p *metricsPage) toolSections(snap metrics.MetricsSnapshot, width int, compact bool) []metricsSection {
	t := snap.Totals
	bars := max(min(width/3, chartMaxBars+1), chartMinHeight)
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
			lines: metricsBarLines(statuses, width, bars, compact, formatCountFloat, HexBlue),
		},
		{
			title: "Tool duration — endmin.gen_ai.tool_duration",
			lines: []string{histogramSummary(snap.Histograms, metrics.NameToolDuration, histogramFormatter(metrics.NameToolDuration))},
		},
		{
			title: "Tool result bytes — endmin.gen_ai.tool_result_bytes",
			lines: []string{histogramSummary(snap.Histograms, metrics.NameToolResultBytes, histogramFormatter(metrics.NameToolResultBytes))},
		},
		{
			title: "Turns — endmin.gen_ai.turns",
			lines: []string{fmt.Sprintf("%d turns", t.Turns)},
		},
		{
			title: "Retries — endmin.gen_ai.retries",
			lines: metricsBarLines(retries, width, bars, compact, formatCountFloat, HexYellow),
		},
		{
			title: "Retry wait — endmin.gen_ai.retry.wait_duration",
			lines: []string{histogramSummary(snap.Histograms, metrics.NameRetryWaitDuration, histogramFormatter(metrics.NameRetryWaitDuration))},
		},
		{
			title: "Failovers — endmin.gen_ai.failovers",
			lines: metricsBarLines(failovers, width, bars, compact, formatCountFloat, HexRed),
		},
	}
}

func metricsBarLines(items []barItem, width, height int, compact bool, format func(float64) string, hex string) []string {
	if len(items) == 0 {
		return []string{chartStyle(HexMuted).Render("no data")}
	}
	if compact {
		return strings.Split(barList(items, width, 0, format), "\n")
	}
	out := barChart(items, width, height, format, hex)
	if out == "" {
		return []string{chartStyle(HexMuted).Render("no data")}
	}
	return strings.Split(out, "\n")
}

func metricsLineLines(values []float64, width int, compact bool, format func(float64) string, hex string) []string {
	if len(values) == 0 {
		return []string{chartStyle(HexMuted).Render("no data")}
	}
	height := 3
	if compact {
		height = 1
	}
	out := lineChart(values, width, height, format, hex)
	if out == "" {
		return []string{chartStyle(HexMuted).Render("no data")}
	}
	return strings.Split(out, "\n")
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
