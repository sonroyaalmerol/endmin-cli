package pages

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const DoMetrics = "metrics/"

type MetricsSource interface {
	Snapshot() metrics.MetricsSnapshot
	RunSnapshot(runID string) (metrics.ScopeSnapshot, bool)
	SessionSnapshot(sessionID string) (metrics.ScopeSnapshot, bool)
	RunIDs() []string
	SessionIDs() []string
	Events(scope metrics.CallScope) []metrics.Envelope
	StoredRuns() ([]string, error)
	ReadRunMetrics(runID string) ([]metrics.Envelope, error)
	MetricHistory(since time.Time) ([]metrics.Envelope, error)
}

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

type storedMetrics struct {
	snapshot  metrics.MetricsSnapshot
	envelopes []metrics.Envelope
}

const maxCachedRuns = 8

type MetricsPage struct {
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

func NewMetricsPage(source MetricsSource) *MetricsPage {
	return &MetricsPage{
		source:  source,
		cache:   map[string]*storedMetrics{},
		loading: map[string]bool{},
		loadErr: map[string]error{},
	}
}

func (p *MetricsPage) scopeKey() string {
	if p.scopeIdx < 0 || p.scopeIdx >= len(p.scopes) {
		return ""
	}
	s := p.scopes[p.scopeIdx]
	return fmt.Sprintf("%d:%s", s.kind, s.id)
}

func (p *MetricsPage) scope() metricsScope {
	if p.scopeIdx < 0 || p.scopeIdx >= len(p.scopes) {
		return metricsScope{kind: scopeAll, label: "All (Live)"}
	}
	return p.scopes[p.scopeIdx]
}

func (p *MetricsPage) RebuildScopes(activeSession, runID string) {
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

func (p *MetricsPage) CycleScope() (string, bool) {
	if len(p.scopes) == 0 {
		return "", false
	}
	p.scopeIdx = (p.scopeIdx + 1) % len(p.scopes)
	return p.PrepareLoad()
}

func (p *MetricsPage) PrepareLoad() (string, bool) {
	s := p.scope()
	if s.kind != scopeStored || p.source == nil {
		return "", false
	}
	if _, ok := p.cache[s.id]; ok || p.loading[s.id] {
		return "", false
	}
	p.loading[s.id] = true
	return s.id, true
}

func (p *MetricsPage) ApplyStoredRuns(runs []string, err error) {
	p.stored = runs
	p.storedErr = err
}

func (p *MetricsPage) ApplyRunLoaded(runID string, envelopes []metrics.Envelope, err error) {
	delete(p.loading, runID)
	if err != nil {
		p.loadErr[runID] = err
		return
	}
	delete(p.loadErr, runID)
	p.cache[runID] = &storedMetrics{snapshot: metrics.Replay(envelopes), envelopes: envelopes}
	if at := slices.Index(p.order, runID); at >= 0 {
		p.order = slices.Delete(p.order, at, at+1)
	}
	p.order = append(p.order, runID)
	p.evictCache()
}

func (p *MetricsPage) evictCache() {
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

func (p *MetricsPage) StartRefresh() {
	p.cache = map[string]*storedMetrics{}
	p.order = nil
	p.loading = map[string]bool{}
	p.loadErr = map[string]error{}
	p.stored = nil
	p.storedErr = nil
	p.insights, p.insightsErr = nil, nil
}

func (p *MetricsPage) StartInsights() bool {
	if p.source == nil || p.insightsLoading {
		return false
	}
	p.insightsLoading = true
	return true
}

func (p *MetricsPage) ApplyInsights(insights metrics.Insights, err error) {
	p.insightsLoading = false
	p.insights, p.insightsErr = &insights, err
}

func (p *MetricsPage) Tab() dashboard.Tab { return p.tab }

func (p *MetricsPage) SetTab(tab dashboard.Tab) { p.tab = tab }

func (p *MetricsPage) Focus(tab dashboard.Tab, session, run string) {
	p.tab = tab
	for i, scope := range p.scopes {
		if run != "" && scope.kind == scopeRun && scope.id == run || run == "" && scope.kind == scopeSession && scope.id == session {
			p.scopeIdx = i
			return
		}
	}
	p.scopeIdx = 0
}

func (p *MetricsPage) NextTab() { p.tab = (p.tab + 1) % dashboard.Count }

func (p *MetricsPage) WantsInsights() bool { return p.tab == dashboard.Insights && p.insights == nil }

func (p *MetricsPage) resolve() (metrics.MetricsSnapshot, []metrics.Envelope, string) {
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

func (p *MetricsPage) insightsNodes() []view.Node {
	switch {
	case p.insightsErr != nil:
		return []view.Node{Text(view.Warning, "metrics history unavailable: "+p.insightsErr.Error())}
	case p.insights == nil:
		return []view.Node{Text(view.Muted, "reading the metrics history of every project…")}
	case p.insights.Units == 0:
		return []view.Node{Text(view.Muted, "no metrics history yet: it fills as runs and sessions work")}
	}
	in := *p.insights
	out := []view.Node{Text(view.Dim, fmt.Sprintf("All projects · %d runs and sessions · %s to %s · kept for storage.keep_metrics",
		in.Units, in.Since.Local().Format(time.DateOnly), in.Until.Local().Format(time.DateOnly)))}
	return append(out, dashboard.History(in)...)
}

func (p *MetricsPage) Nodes() []view.Node {
	tabs := view.Node{ID: "metrics", Kind: view.Block, Label: "Token & cost metrics", Detail: p.scope().label}
	for i, name := range dashboard.Tabs {
		tone := view.Dim
		if dashboard.Tab(i) == p.tab {
			tone = view.Accent
		}
		tabs.Children = append(tabs.Children, view.Node{Kind: view.Text, Text: name, Tone: tone, Do: DoMetrics + strconv.Itoa(i+1)})
		tabs.Actions = append(tabs.Actions, view.Action{Do: DoMetrics + strconv.Itoa(i+1), Key: strconv.Itoa(i + 1)})
	}
	var rows []view.Node
	for row := range slices.Chunk(tabs.Children, 3) {
		rows = append(rows, view.Node{Kind: view.Row, Children: row})
	}
	tabs.Children = rows
	tabs.Actions = append(tabs.Actions,
		view.Action{Do: DoMetrics + "next", Key: "tab", Label: "next tab"},
		view.Action{Do: DoMetrics + "scope", Key: "s", Label: "scope"},
		view.Action{Do: DoMetrics + "refresh", Key: "r", Label: "refresh"},
		view.Action{Do: DoMetrics + "close", Key: "esc", Label: "close"})
	out := []view.Node{tabs}
	if p.tab == dashboard.Insights {
		return append(out, p.insightsNodes()...)
	}
	if p.storedErr != nil {
		out = append(out, Text(view.Warning, "stored runs unavailable: "+p.storedErr.Error()))
	}
	snap, envelopes, placeholder := p.resolve()
	if placeholder == "" && snap.Totals.Calls == 0 && len(envelopes) == 0 {
		placeholder = "no calls recorded yet for this scope"
	}
	if placeholder != "" {
		return append(out, Text(view.Muted, placeholder))
	}
	return append(out, dashboard.Blocks(p.tab, snap, envelopes)...)
}
