package pages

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

func testMetricsPage(t *testing.T, source MetricsSource) *MetricsPage {
	t.Helper()
	p := NewMetricsPage(source)
	if source != nil {
		p.stored = source.(*fakeMetricsSource).stored
	}
	p.RebuildScopes("sess-live", "run-live")
	return p
}

func TestMetricsPageCyclesScopesAndLoadsStoredRunAsynchronously(t *testing.T) {
	source := newFakeMetricsSource(t, true)
	p := testMetricsPage(t, source)
	var labels []string
	for range len(p.scopes) {
		labels = append(labels, p.scope().label)
		if runID, ok := p.CycleScope(); ok {
			envelopes, err := source.ReadRunMetrics(runID)
			if err != nil {
				t.Fatalf("ReadRunMetrics(%s) failed: %v", runID, err)
			}
			p.ApplyRunLoaded(runID, envelopes, err)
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
	runID, ok := p.PrepareLoad()
	if !ok {
		t.Fatal("PrepareLoad reported no load for an uncached stored run")
	}
	envelopes, err := source.ReadRunMetrics(runID)
	if err == nil {
		t.Fatal("ReadRunMetrics succeeded, want the injected read error")
	}
	p.ApplyRunLoaded(runID, envelopes, err)
	_, _, placeholder := p.resolve()
	if !strings.Contains(placeholder, "disk unreadable") {
		t.Fatalf("placeholder = %q, want the read error", placeholder)
	}
}

func TestMetricsPageAppliesLoadedStoredRuns(t *testing.T) {
	p := NewMetricsPage(newFakeMetricsSource(t, true))
	p.RebuildScopes("sess-live", "run-live")
	runs, err := p.source.StoredRuns()
	if err != nil {
		t.Fatalf("StoredRuns failed: %v", err)
	}
	p.ApplyStoredRuns(runs, err)
	p.RebuildScopes("sess-live", "run-live")
	found := false
	for i, s := range p.scopes {
		if s.kind == scopeStored && s.id == "run-stored" {
			found = true
			p.scopeIdx = i
		}
	}
	if !found {
		t.Fatalf("stored run scope missing after ApplyStoredRuns: %+v", p.scopes)
	}
	runID, ok := p.PrepareLoad()
	if !ok {
		t.Fatal("PrepareLoad reported no load for an uncached stored run")
	}
	envelopes, err := p.source.ReadRunMetrics(runID)
	if err != nil {
		t.Fatalf("ReadRunMetrics(%s) failed: %v", runID, err)
	}
	p.ApplyRunLoaded(runID, envelopes, err)
	if _, again := p.PrepareLoad(); again {
		t.Fatal("PrepareLoad reported a second load for a cached stored run, want the cache to serve it")
	}
}

func TestMetricsPageBoundsCachedRuns(t *testing.T) {
	source := newFakeMetricsSource(t, true)
	p := NewMetricsPage(source)
	ids := make([]string, 0, maxCachedRuns+4)
	for i := range maxCachedRuns + 4 {
		ids = append(ids, fmt.Sprintf("run-%02d", i))
	}
	p.source = nil
	p.stored = ids
	p.RebuildScopes("", "")
	for i, id := range ids {
		p.scopeIdx = i + 1
		if got := p.scope(); got.kind != scopeStored || got.id != id {
			t.Fatalf("selected scope = %+v, want stored %s", got, id)
		}
		p.loading[id] = true
		p.ApplyRunLoaded(id, source.storedRuns, nil)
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
	p := NewMetricsPage(source)
	ids := make([]string, 0, maxCachedRuns+2)
	for i := range maxCachedRuns + 2 {
		ids = append(ids, fmt.Sprintf("run-%02d", i))
	}
	p.source = nil
	p.stored = ids
	p.RebuildScopes("", "")
	p.scopeIdx = 1
	if got := p.scope(); got.kind != scopeStored || got.id != ids[0] {
		t.Fatalf("selected scope = %+v, want stored %s", got, ids[0])
	}
	for _, id := range ids {
		p.loading[id] = true
		p.ApplyRunLoaded(id, source.storedRuns, nil)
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
	p := NewMetricsPage(source)
	p.tab = dashboard.Insights
	if got := renderNodes(p.insightsNodes()); !strings.Contains(got, "reading the metrics history") {
		t.Fatalf("insights before loading = %q, want a reading placeholder", got)
	}
	if !p.StartInsights() {
		t.Fatal("StartInsights reported no load for the insights tab")
	}
	history, err := source.MetricHistory(time.Time{})
	if err != nil {
		t.Fatalf("MetricHistory failed: %v", err)
	}
	p.ApplyInsights(metrics.BuildInsights(history), err)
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

func TestInspectionScopesReportedUsageAndBoundsTrace(t *testing.T) {
	source := newFakeMetricsSource(t, true)
	p := testMetricsPage(t, source)
	ctx := metrics.WithScope(t.Context(), metrics.CallScope{RunID: "run-live", SessionID: "sess-live", Stage: "execute", Role: "reviewer"})
	source.collector.RecordCall(ctx, metrics.CallRecord{RequestModel: "example", ContextWindow: 12000, ReplyLimit: 5000, PromptTokens: 3700, Context: metrics.ContextBytes{Schemas: 4096}, Error: "sensitive provider error"})
	source.collector.RecordCall(t.Context(), metrics.CallRecord{RequestModel: "other-session", Context: metrics.ContextBytes{System: 123}})
	for range 2 {
		source.collector.RecordToolCall(ctx, metrics.ToolRecord{Name: "read_file", Input: 1, Status: metrics.ToolOK})
	}
	source.collector.RecordCompaction(ctx, metrics.CompactionRecord{Trigger: "watermark", TokensBefore: 9200, TokensAfter: 4200})
	source.collector.RecordToolCall(ctx, metrics.ToolRecord{Name: "read_file", Input: 1, Status: metrics.ToolOK})
	p.Focus(dashboard.Context, "sess-live", "run-live")
	if p.scope().kind != scopeRun {
		t.Fatalf("wanted active run, got %+v", p.scope())
	}
	got := renderNodes(p.Nodes())
	for _, want := range []string{"example", "Prompt 3700 tokens", "Window 12000 tokens", "Reply limit 5000", "Duplicate calls 1", "Repeated after compaction 1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("context lacks %q: %s", want, got)
		}
	}
	p.Focus(dashboard.Trace, "sess-live", "")
	if p.scope().kind != scopeSession {
		t.Fatalf("wanted active session, got %+v", p.scope())
	}
	trace := renderNodes(p.Nodes())
	for _, want := range []string{"execute reviewer", "Compaction watermark", "read_file", "recovery", "duplicate", "Switch", "Retry", "Cache warm_hit"} {
		if !strings.Contains(trace, want) {
			t.Fatalf("trace lacks %q: %s", want, trace)
		}
	}
	for _, bad := range []string{"sensitive provider error", "other-session"} {
		if strings.Contains(trace+got, bad) {
			t.Fatalf("unexpected detail: %q", bad)
		}
	}
	for i := range 100 {
		source.collector.RecordToolCall(ctx, metrics.ToolRecord{Name: fmt.Sprintf("step-%03d", i)})
	}
	trace = renderNodes(p.Nodes())
	if strings.Count(trace, "step-") != 80 || strings.Index(trace, "step-099") > strings.Index(trace, "step-020") {
		t.Fatalf("want most recent 80 steps, newest first: %s", trace)
	}
}
