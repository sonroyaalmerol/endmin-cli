package app

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

type fakePricing struct{ info map[string]spec.ModelInfo }

func (p fakePricing) Info(provider, id string) (spec.ModelInfo, bool) {
	info, ok := p.info[provider+"/"+id]
	return info, ok
}

// fakeMetricsSource serves a populated live collector plus one stored run, so
// every tab has data to render without touching disk.
type fakeMetricsSource struct {
	collector   *metrics.Collector
	stored      []string
	readErr     error
	storedRuns  []metrics.Envelope
	storedCalls int
}

func newFakeMetricsSource(t *testing.T, priced bool) *fakeMetricsSource {
	t.Helper()
	opts := []metrics.Option{metrics.WithMaxEvents(256)}
	if priced {
		opts = append(opts, metrics.WithPricing(fakePricing{info: map[string]spec.ModelInfo{
			"anthropic/claude-sonnet-4": {CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75, ContextWindow: 200_000},
		}}))
	}
	c := metrics.NewCollector(opts...)
	ctx := metrics.WithScope(t.Context(), metrics.CallScope{RunID: "run-live", SessionID: "sess-live", Stage: "execute", Role: "worker"})
	for i := range 3 {
		c.RecordCall(ctx, metrics.CallRecord{
			Provider: "anthropic", RequestModel: "claude-sonnet-4",
			PromptTokens: int64(1000 + i*500), CompletionTokens: 200, CacheReadTokens: 400, WastedTokens: 50,
			ContextWindow: 20_000, Duration: time.Duration(i+1) * time.Second, TTFT: 250 * time.Millisecond,
		})
		c.RecordRetry(ctx, metrics.RetryRecord{Provider: "anthropic", RequestModel: "claude-sonnet-4", Reason: "rate_limit_429", Attempt: 1, WaitDuration: time.Second})
		c.RecordToolCall(ctx, metrics.ToolRecord{Name: "bash", Status: "error", Duration: 80 * time.Millisecond, ResultBytes: 4096})
		c.RecordCacheTransition(ctx, metrics.CacheTransition{Kind: "warm_hit"})
	}
	c.RecordFailover(ctx, metrics.FailoverRecord{FromProvider: "anthropic", FromModel: "claude-sonnet-4", Reason: "server_5xx"})
	c.RecordCompaction(ctx, metrics.CompactionRecord{Trigger: "overflow", TokensBefore: 900, TokensAfter: 300})

	stored := metrics.NewCollector()
	storedCtx := metrics.WithScope(t.Context(), metrics.CallScope{RunID: "run-stored", SessionID: "sess-stored"})
	stored.RecordCall(storedCtx, metrics.CallRecord{PromptTokens: 700, CompletionTokens: 100, Duration: 2 * time.Second})
	return &fakeMetricsSource{
		collector:   c,
		stored:      []string{"run-stored"},
		storedRuns:  stored.Events(metrics.CallScope{}),
		storedCalls: 1,
	}
}

func (f *fakeMetricsSource) Snapshot() metrics.MetricsSnapshot { return f.collector.Snapshot() }
func (f *fakeMetricsSource) RunSnapshot(runID string) (metrics.ScopeSnapshot, bool) {
	return f.collector.RunSnapshot(runID)
}
func (f *fakeMetricsSource) SessionSnapshot(sessionID string) (metrics.ScopeSnapshot, bool) {
	return f.collector.SessionSnapshot(sessionID)
}
func (f *fakeMetricsSource) RunIDs() []string     { return f.collector.RunIDs() }
func (f *fakeMetricsSource) SessionIDs() []string { return f.collector.SessionIDs() }
func (f *fakeMetricsSource) Events(scope metrics.CallScope) []metrics.Envelope {
	return f.collector.Events(scope)
}
func (f *fakeMetricsSource) StoredRuns() ([]string, error) { return f.stored, nil }
func (f *fakeMetricsSource) MetricHistory(time.Time) ([]metrics.Envelope, error) {
	return append(f.collector.Events(metrics.CallScope{}), f.storedRuns...), nil
}
func (f *fakeMetricsSource) ReadRunMetrics(runID string) ([]metrics.Envelope, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.storedRuns, nil
}

func testMetricsPage(t *testing.T, source MetricsSource) *metricsPage {
	t.Helper()
	p := newMetricsPage(source)
	// Stored runs normally arrive through metricsStoredRunsMsg; preload them so
	// the stored scope is selectable without driving the Bubble Tea loop.
	if source != nil {
		p.stored = source.(*fakeMetricsSource).stored
	}
	p.rebuildScopes("sess-live", "run-live")
	return p
}

func TestMetricsPageCyclesScopesAndLoadsStoredRunAsynchronously(t *testing.T) {
	source := newFakeMetricsSource(t, true)
	p := testMetricsPage(t, source)
	var labels []string
	for range len(p.scopes) {
		labels = append(labels, p.scope().label)
		if cmd := p.cycleScope(); cmd != nil {
			msg := cmd()
			loaded, ok := msg.(metricsRunLoadedMsg)
			if !ok {
				t.Fatalf("cycleScope command returned %T, want metricsRunLoadedMsg", msg)
			}
			if cmd := p.applyRunLoaded(loaded); cmd != nil {
				t.Fatalf("applyRunLoaded returned an unexpected command")
			}
		}
	}
	want := []string{"All (Live)", "Session sess-live", "Run run-live", "Stored run-stored"}
	if strings.Join(labels, ",") != strings.Join(want, ",") {
		t.Fatalf("scopes cycled as %v, want %v", labels, want)
	}

	p.scopeIdx = len(p.scopes) - 1
	snap, _, placeholder := p.resolve()
	if placeholder != "" {
		t.Fatalf("stored run resolve placeholder = %q, want the cached replay", placeholder)
	}
	if snap.Totals.Calls != int64(source.storedCalls) {
		t.Fatalf("stored run calls = %d, want %d from the replayed envelopes", snap.Totals.Calls, source.storedCalls)
	}
}

func TestMetricsPageReportsStoredRunReadErrors(t *testing.T) {
	source := newFakeMetricsSource(t, true)
	source.readErr = errors.New("disk unreadable")
	p := testMetricsPage(t, source)
	p.scopeIdx = len(p.scopes) - 1
	cmd := p.ensureLoaded()
	if cmd == nil {
		t.Fatal("ensureLoaded returned no command for an uncached stored run")
	}
	p.applyRunLoaded(cmd().(metricsRunLoadedMsg))
	_, _, placeholder := p.resolve()
	if !strings.Contains(placeholder, "disk unreadable") {
		t.Fatalf("placeholder = %q, want the read error", placeholder)
	}
}

func TestMetricsPageAppliesLoadedStoredRuns(t *testing.T) {
	p := newMetricsPage(newFakeMetricsSource(t, true))
	p.rebuildScopes("sess-live", "run-live")
	cmd := p.loadStoredRuns()
	msg, ok := cmd().(metricsStoredRunsMsg)
	if !ok {
		t.Fatalf("loadStoredRuns returned %T, want metricsStoredRunsMsg", cmd())
	}
	p.applyStoredRuns(msg)
	p.rebuildScopes("sess-live", "run-live")
	found := false
	for i, s := range p.scopes {
		if s.kind == scopeStored && s.id == "run-stored" {
			found = true
			p.scopeIdx = i
		}
	}
	if !found {
		t.Fatalf("stored run scope missing after metricsStoredRunsMsg: %+v", p.scopes)
	}
	load := p.ensureLoaded()
	if load == nil {
		t.Fatal("ensureLoaded returned no command for an uncached stored run")
	}
	p.applyRunLoaded(load().(metricsRunLoadedMsg))
	if again := p.ensureLoaded(); again != nil {
		t.Fatalf("ensureLoaded returned a second command for a cached stored run, want the cache to serve it")
	}
}

func TestMetricsPageBoundsCachedRuns(t *testing.T) {
	source := newFakeMetricsSource(t, true)
	p := newMetricsPage(source)
	ids := make([]string, 0, maxCachedRuns+4)
	for i := range maxCachedRuns + 4 {
		ids = append(ids, fmt.Sprintf("run-%02d", i))
	}
	p.source = nil
	p.stored = ids
	p.rebuildScopes("", "")
	for i, id := range ids {
		p.scopeIdx = i + 1
		if got := p.scope(); got.kind != scopeStored || got.id != id {
			t.Fatalf("selected scope = %+v, want stored %s", got, id)
		}
		p.loading[id] = true
		if cmd := p.applyRunLoaded(metricsRunLoadedMsg{runID: id, envelopes: source.storedRuns}); cmd != nil {
			t.Fatalf("applyRunLoaded for %s returned an unexpected command", id)
		}
		if len(p.cache) > maxCachedRuns {
			t.Fatalf("cache holds %d runs after loading %d, want at most %d", len(p.cache), i+1, maxCachedRuns)
		}
		if _, ok := p.cache[id]; !ok {
			t.Fatalf("displayed run %s was evicted after loading %d runs", id, i+1)
		}
	}
	if _, ok := p.cache[ids[0]]; ok {
		t.Fatalf("oldest run %s is still cached, want it evicted", ids[0])
	}
	newest := ids[len(ids)-1]
	if _, ok := p.cache[newest]; !ok {
		t.Fatalf("newest run %s is not cached", newest)
	}
}

func TestMetricsPageKeepsDisplayedRunWhileEvicting(t *testing.T) {
	source := newFakeMetricsSource(t, true)
	p := newMetricsPage(source)
	ids := make([]string, 0, maxCachedRuns+2)
	for i := range maxCachedRuns + 2 {
		ids = append(ids, fmt.Sprintf("run-%02d", i))
	}
	p.source = nil
	p.stored = ids
	p.rebuildScopes("", "")
	p.scopeIdx = 1
	if got := p.scope(); got.kind != scopeStored || got.id != ids[0] {
		t.Fatalf("selected scope = %+v, want stored %s", got, ids[0])
	}
	for _, id := range ids {
		p.loading[id] = true
		p.applyRunLoaded(metricsRunLoadedMsg{runID: id, envelopes: source.storedRuns})
	}
	if len(p.cache) > maxCachedRuns {
		t.Fatalf("cache holds %d runs, want at most %d", len(p.cache), maxCachedRuns)
	}
	if _, ok := p.cache[ids[0]]; !ok {
		t.Fatalf("displayed run %s was evicted", ids[0])
	}
	if _, ok := p.cache[ids[1]]; ok {
		t.Fatalf("undisplayed old run %s is still cached, want it evicted instead of the displayed run", ids[1])
	}
}

func TestInsightsTabReadsEveryProjectsHistory(t *testing.T) {
	source := newFakeMetricsSource(t, true)
	p := newMetricsPage(source)
	p.tab = dashboard.Insights
	if got := renderNodes(p.insightsNodes()); !strings.Contains(got, "reading the metrics history") {
		t.Fatalf("insights before loading = %q, want a reading placeholder", got)
	}
	p.applyInsights(p.loadInsights()().(metricsInsightsMsg))
	got := renderNodes(p.insightsNodes())
	for _, want := range []string{"All projects", "anthropic/claude-sonnet-4", "bash", "Scope drift", "Environments"} {
		if !strings.Contains(got, want) {
			t.Fatalf("insights tab lacks %q:\n%s", want, got)
		}
	}
}

func renderNodes(nodes []view.Node) string {
	var b strings.Builder
	var walk func([]view.Node)
	walk = func(nodes []view.Node) {
		for _, n := range nodes {
			b.WriteString(n.Label + " " + n.Text)
			for _, span := range n.Spans {
				b.WriteString(span.Text)
			}
			b.WriteString("\n")
			for _, row := range n.Rows {
				for _, c := range row {
					b.WriteString(c.Text + " ")
				}
				b.WriteString("\n")
			}
			walk(n.Children)
		}
	}
	walk(nodes)
	return b.String()
}
