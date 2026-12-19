package app

import (
	"fmt"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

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

const maxCachedRuns = 8

type metricsPage struct {
	source    MetricsSource
	tab       dashboard.Tab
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
	if p.tab == dashboard.Insights {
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

type metricsInsightsMsg struct {
	insights metrics.Insights
	err      error
}

func (p *metricsPage) loadInsights() Cmd {
	if p.source == nil || p.insightsLoading {
		return nil
	}
	p.insightsLoading = true
	source := p.source
	return func() Msg {
		history, err := source.MetricHistory(time.Time{})
		return metricsInsightsMsg{insights: metrics.BuildInsights(history), err: err}
	}
}

func (p *metricsPage) applyInsights(msg metricsInsightsMsg) {
	p.insightsLoading = false
	p.insights, p.insightsErr = &msg.insights, msg.err
}

func (p *metricsPage) insightsNodes() []view.Node {
	switch {
	case p.insightsErr != nil:
		return []view.Node{text(view.Warning, "metrics history unavailable: "+p.insightsErr.Error())}
	case p.insights == nil:
		return []view.Node{text(view.Muted, "reading the metrics history of every project…")}
	case p.insights.Units == 0:
		return []view.Node{text(view.Muted, "no metrics history yet: it fills as runs and sessions work")}
	}
	in := *p.insights
	out := []view.Node{text(view.Dim, fmt.Sprintf("All projects · %d runs and sessions · %s to %s · kept for storage.keep_metrics",
		in.Units, in.Since.Local().Format(time.DateOnly), in.Until.Local().Format(time.DateOnly)))}
	return append(out, dashboard.History(in)...)
}

// nodes is the page: its sections, and what can be done there.
func (p *metricsPage) nodes() []view.Node {
	tabs := view.Node{ID: "metrics", Kind: view.Block, Label: "Token & cost metrics", Detail: p.scope().label}
	for i, name := range dashboard.Tabs {
		tone := view.Dim
		if dashboard.Tab(i) == p.tab {
			tone = view.Accent
		}
		tabs.Children = append(tabs.Children, view.Node{Kind: view.Text, Text: name, Tone: tone, Do: doMetrics + itoa(i+1)})
		tabs.Actions = append(tabs.Actions, view.Action{Do: doMetrics + itoa(i+1), Key: itoa(i + 1)})
	}
	tabs.Children = []view.Node{{Kind: view.Row, Children: tabs.Children}}
	tabs.Actions = append(tabs.Actions,
		view.Action{Do: doMetrics + "next", Key: "tab", Label: "next tab"},
		view.Action{Do: doMetrics + "scope", Key: "s", Label: "scope"},
		view.Action{Do: doMetrics + "refresh", Key: "r", Label: "refresh"},
		view.Action{Do: doMetrics + "close", Key: "esc", Label: "close"})
	out := []view.Node{tabs}
	if p.tab == dashboard.Insights {
		return append(out, p.insightsNodes()...)
	}
	if p.storedErr != nil {
		out = append(out, text(view.Warning, "stored runs unavailable: "+p.storedErr.Error()))
	}
	snap, envelopes, placeholder := p.resolve()
	if placeholder == "" && snap.Totals.Calls == 0 && len(envelopes) == 0 {
		placeholder = "no calls recorded yet for this scope"
	}
	if placeholder != "" {
		return append(out, text(view.Muted, placeholder))
	}
	return append(out, dashboard.Blocks(p.tab, snap, envelopes)...)
}
