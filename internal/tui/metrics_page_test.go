package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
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
func (f *fakeMetricsSource) ReadRunMetrics(runID string) ([]metrics.Envelope, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.storedRuns, nil
}

func renderMetricsPage(t *testing.T, p *metricsPage, width, height int) string {
	t.Helper()
	return stripped(p.Render(width, height))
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

func TestMetricsPageOverviewShowsKPIsAndCharts(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	out := renderMetricsPage(t, p, 120, 40)
	for _, want := range []string{
		"Token & cost metrics", "1 Overview", "[All (Live)]",
		"Tokens ", "Cost $", "Calls 3", "Cache hit", "peak context",
		"Token mix — gen_ai.client.token.usage",
		"Cost by model — endmin.gen_ai.cost",
		"Per-call token volume",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("overview missing %q:\n%s", want, out)
		}
	}
}

func TestMetricsPageUnpricedShowsTokensByModelInsteadOfUSD(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, false))
	out := renderMetricsPage(t, p, 120, 40)
	if !strings.Contains(out, "n/a (unpriced)") {
		t.Fatalf("unpriced overview did not say so:\n%s", out)
	}
	if !strings.Contains(out, "Tokens by model — gen_ai.client.token.usage") {
		t.Fatalf("unpriced overview did not switch to token bars:\n%s", out)
	}
}

func TestMetricsPageTokensTabCoversTokenAndCostMetrics(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	p.tab = metricsTabTokens
	out := renderMetricsPage(t, p, 140, 80)
	for _, want := range []string{
		"Tokens by model — gen_ai.client.token.usage",
		"Tokens by stage — gen_ai.client.token.usage",
		"cache_read", "cache_write_5m", "cache_write_1h", "uncached",
		"Cache transitions — endmin.gen_ai.cache.transitions",
		"Wasted — endmin.gen_ai.wasted_tokens",
		"Cost by component — endmin.gen_ai.cost",
		"Cost by tier — endmin.gen_ai.cost",
		"Cache savings — endmin.gen_ai.cost.cache_savings",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("tokens tab missing %q:\n%s", want, out)
		}
	}
}

func TestMetricsPageLatencyTabCoversLatencyAndCompactionMetrics(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	p.tab = metricsTabLatency
	out := renderMetricsPage(t, p, 140, 80)
	for _, want := range []string{
		"Context fill — endmin.gen_ai.context.fill_ratio",
		"Time to first token — gen_ai.server.time_to_first_token",
		"Call duration — gen_ai.client.operation.duration",
		"Time per output token — gen_ai.server.time_per_output_token",
		"Compactions — endmin.gen_ai.compactions",
		"endmin.gen_ai.compaction.tokens_saved",
		"min ", "avg ", "max ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("latency tab missing %q:\n%s", want, out)
		}
	}
}

func TestMetricsPageToolsTabCoversToolAndReliabilityMetrics(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	p.tab = metricsTabTools
	out := renderMetricsPage(t, p, 140, 80)
	for _, want := range []string{
		"Tool calls — endmin.gen_ai.tool_calls",
		"Tool duration — endmin.gen_ai.tool_duration",
		"Tool result bytes — endmin.gen_ai.tool_result_bytes",
		"Turns — endmin.gen_ai.turns",
		"Retries — endmin.gen_ai.retries",
		"Retry wait — endmin.gen_ai.retry.wait_duration",
		"Failovers — endmin.gen_ai.failovers",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("tools tab missing %q:\n%s", want, out)
		}
	}
}

func TestMetricsPageNarrowLayoutStacksCharts(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	for _, width := range []int{40, 60} {
		out := renderMetricsPage(t, p, width, 30)
		for i, line := range strings.Split(out, "\n") {
			if got := ansi.StringWidth(line); got > width {
				t.Fatalf("width %d line %d is %d columns: %q", width, i+1, got, line)
			}
		}
	}
}

func TestMetricsPageTwoColumnChartsAreBuiltAtColumnWidth(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	p.tab = metricsTabLatency
	out := renderMetricsPage(t, p, 120, 80)
	if strings.Contains(out, "…") {
		t.Fatalf("a chart was built at full width and truncated inside its 59-column column:\n%s", out)
	}
	if !strings.Contains(out, "│") {
		t.Fatalf("latency charts at 120 columns did not render streamlinechart axes:\n%s", out)
	}
}

func TestMetricsPageRendersAllSizesWithoutPanic(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	for tab := range metricsTabCount {
		p.tab = tab
		for _, size := range []struct{ w, h int }{{0, 0}, {40, 20}, {60, 30}, {120, 40}} {
			out := p.Render(size.w, size.h)
			if out == "" {
				t.Fatalf("tab %d size %dx%d rendered empty", tab, size.w, size.h)
			}
		}
	}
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

func TestMetricsPageSurfacesAStoredRunsListingError(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	p.applyStoredRuns(metricsStoredRunsMsg{err: errors.New("store locked")})
	if out := renderMetricsPage(t, p, 120, 40); !strings.Contains(out, "stored runs unavailable: store locked") {
		t.Fatalf("view = %q, want the listing error shown above the body", out)
	}
}

func TestMetricsPageShowsPlaceholderWithoutSourceOrData(t *testing.T) {
	p := testMetricsPage(t, nil)
	if out := renderMetricsPage(t, p, 80, 24); !strings.Contains(out, "not wired") {
		t.Fatalf("nil source view = %q, want the not wired placeholder", out)
	}
	empty := testMetricsPage(t, newFakeMetricsSource(t, true))
	empty.source = &fakeMetricsSource{collector: metrics.NewCollector()}
	out := renderMetricsPage(t, empty, 80, 24)
	if !strings.Contains(out, "no calls recorded") {
		t.Fatalf("empty source view = %q, want the no calls placeholder", out)
	}
}

func TestMetricsPageHandleKeySwitchesTabsScrollsAndCloses(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	if _, closed := p.handleKey(typeKey('2', "2")); closed || p.tab != metricsTabTokens {
		t.Fatalf("tab after '2' = %d closed=%v, want tokens tab", p.tab, closed)
	}
	if _, _ = p.handleKey(tabKey()); p.tab != metricsTabLatency {
		t.Fatalf("tab after tab = %d, want latency", p.tab)
	}
	if _, _ = p.handleKey(shiftTabKey()); p.tab != metricsTabTokens {
		t.Fatalf("tab after shift+tab = %d, want tokens", p.tab)
	}
	p.handleKey(typeKey('j', "j"))
	if p.scroll != 1 {
		t.Fatalf("scroll after 'j' = %d, want 1", p.scroll)
	}
	p.handleKey(typeKey('k', "k"))
	if p.scroll != 0 {
		t.Fatalf("scroll after 'k' = %d, want 0", p.scroll)
	}
	if _, closed := p.handleKey(escKey()); !closed {
		t.Fatal("esc did not close the page")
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

func TestMetricsPageRefreshClearsTheCachedSnapshotAndReadError(t *testing.T) {
	p := testMetricsPage(t, newFakeMetricsSource(t, true))
	p.scopeIdx = len(p.scopes) - 1
	p.cache["run-stored"] = &storedMetrics{snapshot: metrics.MetricsSnapshot{Totals: metrics.ScopeSnapshot{Calls: 7}}}
	p.loadErr["run-stored"] = errors.New("disk unreadable")

	cmd, closed := p.handleKey(typeKey('r', "r"))
	if closed || cmd == nil {
		t.Fatalf("'r' returned cmd=%v closed=%v, want a stored-run reload", cmd, closed)
	}
	msg, ok := cmd().(metricsStoredRunsMsg)
	if !ok {
		t.Fatalf("refresh command returned %T, want metricsStoredRunsMsg", cmd())
	}
	p.applyStoredRuns(msg)
	if load := p.ensureLoaded(); load == nil {
		t.Fatal("ensureLoaded after refresh returned no command, want the run re-read from disk")
	}
	if _, _, placeholder := p.resolve(); !strings.Contains(placeholder, "loading") {
		t.Fatalf("resolve after refresh placeholder = %q, want the cleared cache to be loading again", placeholder)
	}
}

func TestMetricsPageWheelScrollsTheMetricsBody(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.opts.Metrics = newFakeMetricsSource(t, true)
	m.ui.metricsPage = newMetricsPage(m.opts.Metrics)
	m.ui.metricsPage.rebuildScopes("sess-live", "run-live")
	resizeApp(m, goldenSize{W: 40, H: 20})
	before := m.ui.metricsPage.scroll
	m = step(t, m, tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if m.ui.metricsPage.scroll <= before {
		t.Fatalf("wheel down left metrics scroll at %d, want it to advance from %d", m.ui.metricsPage.scroll, before)
	}
	if m.top != 0 {
		t.Fatalf("transcript scroll moved to %d while the metrics page is open", m.top)
	}
}
