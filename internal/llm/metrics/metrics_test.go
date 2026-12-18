package metrics_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type sinkCall struct {
	kind  string
	name  string
	unit  string
	value float64
	attrs metrics.Attrs
}

type mockSink struct {
	mu    sync.Mutex
	calls []sinkCall
}

func (s *mockSink) IncCounter(name, unit string, delta float64, attrs metrics.Attrs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, sinkCall{kind: "counter", name: name, unit: unit, value: delta, attrs: attrs})
}

func (s *mockSink) ObserveHistogram(name, unit string, value float64, attrs metrics.Attrs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, sinkCall{kind: "histogram", name: name, unit: unit, value: value, attrs: attrs})
}

func (s *mockSink) SetGauge(name, unit string, value float64, attrs metrics.Attrs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, sinkCall{kind: "gauge", name: name, unit: unit, value: value, attrs: attrs})
}

func (s *mockSink) find(kind, name string) (sinkCall, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if c.kind == kind && c.name == name {
			return c, true
		}
	}
	return sinkCall{}, false
}

func (s *mockSink) all() []sinkCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sinkCall(nil), s.calls...)
}

type stubPricing struct {
	info map[string]spec.ModelInfo
}

func (p stubPricing) Info(provider, id string) (spec.ModelInfo, bool) {
	info, ok := p.info[provider+"/"+id]
	return info, ok
}

type recordingWriter struct {
	mu      sync.Mutex
	appends []writerAppend
	err     error
}

type writerAppend struct {
	runID string
	env   metrics.Envelope
}

func (w *recordingWriter) AppendMetric(runID string, record metrics.Envelope) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.appends = append(w.appends, writerAppend{runID: runID, env: record})
	return nil
}

func closeTo(got, want float64) bool { return math.Abs(got-want) < 1e-9 }

func TestCatalogDeclaresEveryMetricWithoutHighCardinalityLabels(t *testing.T) {
	defs := metrics.Catalog()
	if len(defs) != 20 {
		t.Fatalf("Catalog() has %d metrics, want 20 covering OTel GenAI, cost optimization and harness insights", len(defs))
	}
	seen := map[string]bool{}
	for _, def := range defs {
		if seen[def.Name] {
			t.Fatalf("metric %q is declared twice", def.Name)
		}
		seen[def.Name] = true
		if def.Unit == "" || def.Description == "" {
			t.Fatalf("metric %q must declare a unit and description, got unit=%q description=%q", def.Name, def.Unit, def.Description)
		}
		switch def.Kind {
		case metrics.InstrumentCounter, metrics.InstrumentGauge:
			if len(def.Buckets) != 0 {
				t.Fatalf("metric %q is a %s and must not declare histogram buckets", def.Name, def.Kind)
			}
		case metrics.InstrumentHistogram:
			if len(def.Buckets) == 0 {
				t.Fatalf("histogram %q must declare buckets", def.Name)
			}
		default:
			t.Fatalf("metric %q has unknown instrument kind %q", def.Name, def.Kind)
		}
		for _, key := range def.LabelKeys {
			if key == "run_id" || key == "session_id" || key == "endmin.run_id" || key == "endmin.session_id" {
				t.Fatalf("metric %q declares high-cardinality label %q", def.Name, key)
			}
		}
	}
	defs[0].Name = "mutated"
	if metrics.Catalog()[0].Name == "mutated" {
		t.Fatal("Catalog() returned the backing slice, so a caller can rewrite the catalog")
	}
}

func TestWithScopeMergesOntoParentAndToleratesNilContext(t *testing.T) {
	parent := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-1", Stage: "execute"})
	child := metrics.WithScope(parent, metrics.CallScope{Role: "implementer", Operation: "chat"})
	got := metrics.ScopeFromContext(child)
	want := metrics.CallScope{RunID: "run-1", SessionID: "sess-1", Stage: "execute", Role: "implementer", Operation: "chat"}
	if got != want {
		t.Fatalf("merged scope = %+v, want %+v so nested callers keep the parent run and session", got, want)
	}
	var none context.Context
	if fromNil := metrics.ScopeFromContext(none); fromNil != (metrics.CallScope{}) {
		t.Fatalf("ScopeFromContext(nil) = %+v, want the zero scope", fromNil)
	}
	nilCtx := metrics.WithScope(none, metrics.CallScope{RunID: "run-2"})
	if got := metrics.ScopeFromContext(nilCtx); got.RunID != "run-2" {
		t.Fatalf("WithScope(nil, ...) lost RunID: got %+v", got)
	}
}

func TestSinkReceivesBoundedOTelSeries(t *testing.T) {
	sink := &mockSink{}
	c := metrics.NewCollector(metrics.WithSink(sink))
	ctx := metrics.WithScope(context.Background(), metrics.CallScope{
		RunID: "run-secret", SessionID: "sess-secret", Stage: "implement", Role: "implementer", Operation: "chat",
	})
	c.RecordCall(ctx, metrics.CallRecord{
		Provider: "anthropic", RequestModel: "claude-sonnet-4", ResponseModel: "claude-sonnet-4-20260101",
		FinishReason: "stop", ServiceTier: "priority",
		PromptTokens: 1000, CompletionTokens: 200, ReasoningTokens: 50,
		CacheReadTokens: 400, CacheWriteTokens: 300,
		TTFT: 500 * time.Millisecond, Duration: 2 * time.Second,
	})

	for _, call := range sink.all() {
		labels := call.attrs.Labels()
		for _, key := range []string{"run_id", "session_id", "endmin.run_id", "endmin.session_id"} {
			if _, ok := labels[key]; ok {
				t.Fatalf("metric %s carries high-cardinality label %s", call.name, key)
			}
		}
		if call.attrs.Stage != "implement" || call.attrs.Role != "implementer" {
			t.Fatalf("metric %s lost its bounded scope labels: %+v", call.name, call.attrs)
		}
		if call.name == metrics.NameTokenUsage {
			if call.attrs.Operation != "chat" {
				t.Fatalf("metric %s lost its operation label: %+v", call.name, call.attrs)
			}
			if labels["gen_ai.token.type"] == "" || labels["gen_ai.operation.name"] != "chat" {
				t.Fatalf("metric %s labels = %v, want canonical gen_ai.token.type and gen_ai.operation.name keys", call.name, labels)
			}
		}
	}

	// Input is the uncached remainder so input + cache_read + cache_write equals
	// the prompt without double counting.
	for _, tc := range []struct {
		tokenType string
		want      float64
	}{
		{"input", 300}, {"output", 200}, {"cache_read", 400}, {"cache_write", 300}, {"reasoning", 50},
	} {
		found := false
		for _, call := range sink.all() {
			if call.name != metrics.NameTokenUsage || call.attrs.TokenType != tc.tokenType {
				continue
			}
			if call.unit != "{token}" || call.value != tc.want {
				t.Fatalf("token usage %s = %v %s, want %v {token}", tc.tokenType, call.value, call.unit, tc.want)
			}
			found = true
		}
		if !found {
			t.Fatalf("no %s counter emitted for token type %s", metrics.NameTokenUsage, tc.tokenType)
		}
	}

	if call, ok := sink.find("histogram", metrics.NameOperationDuration); !ok || call.unit != "s" || call.value != 2 {
		t.Fatalf("operation duration = %+v (found=%v), want 2 s", call, ok)
	}
	if call, ok := sink.find("histogram", metrics.NameTimeToFirstToken); !ok || call.unit != "s" || call.value != 0.5 {
		t.Fatalf("time to first token = %+v (found=%v), want 0.5 s", call, ok)
	}
	wantTPOT := 1.5 / 200
	if call, ok := sink.find("histogram", metrics.NameTimePerOutputToken); !ok || !closeTo(call.value, wantTPOT) {
		t.Fatalf("time per output token = %+v (found=%v), want %v s", call, ok, wantTPOT)
	}
	if call, ok := sink.find("counter", metrics.NameTurns); !ok || call.unit != "{turn}" || call.value != 1 {
		t.Fatalf("turns = %+v (found=%v), want 1 {turn}", call, ok)
	}
	if call, ok := sink.find("counter", metrics.NameCost); ok && call.value != 0 {
		t.Fatalf("cost without a ModelInfoer = %v, want 0 because no vendor price table is hardcoded", call.value)
	}
}

func TestPricingComputesBreakdownCacheSavingsAndWastedCost(t *testing.T) {
	pricing := stubPricing{info: map[string]spec.ModelInfo{
		"anthropic/claude-sonnet-4": {CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75, CacheWrite5m: 3.75, CacheWrite1h: 6, ContextWindow: 200_000},
	}}
	sink := &mockSink{}
	c := metrics.NewCollector(metrics.WithPricing(pricing), metrics.WithSink(sink))
	c.RecordCall(context.Background(), metrics.CallRecord{
		Provider: "anthropic", RequestModel: "claude-sonnet-4", Error: "upstream 500",
		PromptTokens: 1000, CompletionTokens: 200, CacheReadTokens: 400,
		CacheWriteTokens: 300, CacheWrite5mTokens: 200, CacheWrite1hTokens: 100, WastedTokens: 100,
		Duration: time.Second,
	})

	totals := c.Snapshot().Totals
	want := spec.ModelInfo{CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75, CacheWrite5m: 3.75, CacheWrite1h: 6}.
		EstimateCostBreakdown(1000, 200, 400, 300, 200, 100)
	if !closeTo(totals.Cost.UncachedInput, want.UncachedInput) || !closeTo(totals.Cost.CacheWrite, want.CacheWrite) ||
		!closeTo(totals.Cost.Total, want.Total) || !closeTo(totals.Cost.CacheSavings, want.CacheSavings) {
		t.Fatalf("cost breakdown = %+v, want %+v", totals.Cost, want)
	}
	if !closeTo(totals.WastedCostUSD, 100*3/1e6) {
		t.Fatalf("wasted cost = %v, want %v charged at the input rate", totals.WastedCostUSD, 100*3/1e6)
	}
	if totals.FailedCalls != 1 || totals.WastedTokens != 100 {
		t.Fatalf("failed calls = %d, wasted tokens = %d, want 1 and 100", totals.FailedCalls, totals.WastedTokens)
	}
	if call, ok := sink.find("counter", metrics.NameCostCacheSavings); !ok || !closeTo(call.value, want.CacheSavings) || call.unit != "USD" {
		t.Fatalf("cache savings = %+v (found=%v), want %v USD", call, ok, want.CacheSavings)
	}
	if call, ok := sink.find("histogram", metrics.NameContextFillRatio); !ok || !closeTo(call.value, 1000.0/200_000) {
		t.Fatalf("context fill ratio = %+v (found=%v), want %v from the model's context window", call, ok, 1000.0/200_000)
	}
}

func TestPersistedCallEnvelopeCarriesComputedCost(t *testing.T) {
	pricing := stubPricing{info: map[string]spec.ModelInfo{
		"anthropic/claude-sonnet-4": {CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75, CacheWrite5m: 3.75, CacheWrite1h: 6},
	}}
	writer := &recordingWriter{}
	c := metrics.NewCollector(metrics.WithPricing(pricing), metrics.WithRunWriter(writer))
	ctx := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1"})
	c.RecordCall(ctx, metrics.CallRecord{
		Provider: "anthropic", RequestModel: "claude-sonnet-4",
		PromptTokens: 1000, CompletionTokens: 200, CacheReadTokens: 400, CacheWriteTokens: 300,
		Duration: time.Second,
	})

	if len(writer.appends) != 1 {
		t.Fatalf("writer received %d envelopes, want 1 for the scoped call", len(writer.appends))
	}
	var call metrics.CallRecord
	if err := json.Unmarshal(writer.appends[0].env.Data, &call); err != nil {
		t.Fatalf("unmarshal call envelope: %v", err)
	}
	want := spec.ModelInfo{CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75}.
		EstimateCostBreakdown(1000, 200, 400, 300, 0, 0)
	if call.Cost.Total <= 0 || !closeTo(call.Cost.Total, want.Total) || !closeTo(call.Cost.Output, want.Output) {
		t.Fatalf("persisted call cost = %+v, want %+v with a positive total from the configured pricing", call.Cost, want)
	}
}

func TestTierOnlyCacheWritesEmitTierCountersAndUncachedInput(t *testing.T) {
	pricing := stubPricing{info: map[string]spec.ModelInfo{
		"anthropic/claude-sonnet-4": {CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite5m: 3.75, CacheWrite1h: 6},
	}}
	sink := &mockSink{}
	c := metrics.NewCollector(metrics.WithPricing(pricing), metrics.WithSink(sink))
	c.RecordCall(context.Background(), metrics.CallRecord{
		Provider: "anthropic", RequestModel: "claude-sonnet-4",
		PromptTokens: 1000, CompletionTokens: 200, CacheReadTokens: 400,
		CacheWrite5mTokens: 200, CacheWrite1hTokens: 100,
		Duration: time.Second,
	})

	for _, tc := range []struct {
		tokenType string
		want      float64
	}{
		{"input", 300}, {"cache_write_5m", 200}, {"cache_write_1h", 100},
	} {
		found := false
		for _, call := range sink.all() {
			if call.name != metrics.NameTokenUsage || call.attrs.TokenType != tc.tokenType {
				continue
			}
			if call.value != tc.want {
				t.Fatalf("token usage %s = %v, want %v", tc.tokenType, call.value, tc.want)
			}
			found = true
		}
		if !found {
			t.Fatalf("no %s counter emitted for token type %s", metrics.NameTokenUsage, tc.tokenType)
		}
	}
	if got := c.Snapshot().Totals.UncachedInputTokens; got != 300 {
		t.Fatalf("UncachedInputTokens = %d, want 300 so tier-only cache writes are excluded from uncached input", got)
	}
}

func TestDerivedRatiosAndContextStats(t *testing.T) {
	c := metrics.NewCollector()
	c.RecordCall(context.Background(), metrics.CallRecord{
		PromptTokens: 1000, CompletionTokens: 200, ReasoningTokens: 50,
		CacheReadTokens: 400, CacheWriteTokens: 100, ContextWindow: 10_000,
		Duration: 2 * time.Second, TTFT: 500 * time.Millisecond,
	})
	c.RecordCall(context.Background(), metrics.CallRecord{
		PromptTokens: 3000, CompletionTokens: 100, ContextWindow: 10_000,
		Duration: 8 * time.Second,
	})

	s := c.Snapshot().Totals
	if !closeTo(s.CacheHitRatio, 400.0/4000) {
		t.Fatalf("CacheHitRatio = %v, want %v", s.CacheHitRatio, 400.0/4000)
	}
	if !closeTo(s.UncachedInputRatio, 3500.0/4000) {
		t.Fatalf("UncachedInputRatio = %v, want %v so cache writes are not counted as uncached", s.UncachedInputRatio, 3500.0/4000)
	}
	if !closeTo(s.ReasoningRatio, 50.0/300) {
		t.Fatalf("ReasoningRatio = %v, want %v", s.ReasoningRatio, 50.0/300)
	}
	if !closeTo(s.AvgContextFillRatio, (0.1+0.3)/2) {
		t.Fatalf("AvgContextFillRatio = %v, want %v", s.AvgContextFillRatio, (0.1+0.3)/2)
	}
	if s.PeakContextTokens != 3000 {
		t.Fatalf("PeakContextTokens = %d, want 3000", s.PeakContextTokens)
	}
	if !closeTo(s.TokensPerSecond, 300.0/10) {
		t.Fatalf("TokensPerSecond = %v, want %v", s.TokensPerSecond, 300.0/10)
	}
	if s.TTFTCount != 1 || s.TotalTTFT != 500*time.Millisecond {
		t.Fatalf("TTFT count = %d total = %v, want 1 and 500ms", s.TTFTCount, s.TotalTTFT)
	}
}

func TestRunWriterPersistsScopedEnvelopesAndSurvivesWriteErrors(t *testing.T) {
	clock := func() time.Time { return time.Unix(1700000000, 0) }
	writer := &recordingWriter{}
	c := metrics.NewCollector(metrics.WithRunWriter(writer), metrics.WithClock(clock))
	scoped := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-1", Stage: "execute"})
	c.RecordCall(context.Background(), metrics.CallRecord{PromptTokens: 50, Duration: time.Second})
	c.RecordCall(scoped, metrics.CallRecord{PromptTokens: 100, CompletionTokens: 20, Duration: 2 * time.Second})
	c.RecordCompaction(scoped, metrics.CompactionRecord{Trigger: "overflow", TokensBefore: 900, TokensAfter: 300})

	if len(writer.appends) != 2 {
		t.Fatalf("writer received %d envelopes, want 2 for the scoped call and compaction (a call with neither run nor session has nothing to belong to)", len(writer.appends))
	}
	first := writer.appends[0]
	if first.runID != "run-1" || first.env.Kind != "call" || first.env.Scope.SessionID != "sess-1" {
		t.Fatalf("first envelope = %+v, want kind call under run-1/sess-1", first)
	}
	if !first.env.Timestamp.Equal(clock()) {
		t.Fatalf("envelope timestamp = %v, want the injected clock %v", first.env.Timestamp, clock())
	}
	var call metrics.CallRecord
	if err := json.Unmarshal(first.env.Data, &call); err != nil || call.PromptTokens != 100 || call.CompletionTokens != 20 {
		t.Fatalf("call envelope data = %+v (err=%v), want the recorded 100 prompt and 20 completion tokens", call, err)
	}
	second := writer.appends[1]
	var compaction metrics.CompactionRecord
	if err := json.Unmarshal(second.env.Data, &compaction); err != nil || compaction.TokensSaved != 600 {
		t.Fatalf("compaction envelope data = %+v (err=%v), want 600 tokens saved derived from before minus after", compaction, err)
	}

	writer.err = errors.New("disk full")
	c.RecordCall(scoped, metrics.CallRecord{PromptTokens: 7, Duration: time.Second})
	if got := c.Snapshot().Totals.PromptTokens; got != 157 {
		t.Fatalf("totals prompt tokens after a writer error = %d, want 157 so persistence failures never drop in-memory metrics", got)
	}
}

func TestMaxScopesEvictsOldestRunWhilePreservingTotals(t *testing.T) {
	c := metrics.NewCollector(metrics.WithMaxScopes(2))
	for _, runID := range []string{"run-1", "run-2", "run-3"} {
		ctx := metrics.WithScope(context.Background(), metrics.CallScope{RunID: runID})
		c.RecordCall(ctx, metrics.CallRecord{PromptTokens: 100, Duration: time.Second})
	}
	if _, ok := c.RunSnapshot("run-1"); ok {
		t.Fatal("run-1 is still retained after exceeding WithMaxScopes(2); the oldest run must be evicted")
	}
	if _, ok := c.RunSnapshot("run-2"); !ok {
		t.Fatal("run-2 was evicted instead of run-1")
	}
	got, ok := c.RunSnapshot("run-3")
	if !ok || got.PromptTokens != 100 {
		t.Fatalf("run-3 snapshot = (%+v, %v), want 100 prompt tokens", got, ok)
	}
	if totals := c.Snapshot().Totals; totals.PromptTokens != 300 || totals.Calls != 3 {
		t.Fatalf("aggregate totals = %d prompt tokens across %d calls, want 300 across 3 so eviction keeps totals exact", totals.PromptTokens, totals.Calls)
	}
}

func TestSessionSnapshotTracksOnlyItsSession(t *testing.T) {
	c := metrics.NewCollector()
	ctx := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-a"})
	c.RecordCall(ctx, metrics.CallRecord{PromptTokens: 100, Duration: time.Second})
	other := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-b"})
	c.RecordToolCall(other, metrics.ToolRecord{Name: "bash", Status: "denied", Duration: time.Second, ResultBytes: 12})

	a, ok := c.SessionSnapshot("sess-a")
	if !ok || a.Calls != 1 || a.ToolCalls != 0 {
		t.Fatalf("sess-a = (%+v, %v), want 1 call and 0 tool calls", a, ok)
	}
	b, ok := c.SessionSnapshot("sess-b")
	if !ok || b.ToolCalls != 1 || b.ToolDenied != 1 || b.ToolResultBytes != 12 {
		t.Fatalf("sess-b = (%+v, %v), want 1 denied tool call returning 12 bytes", b, ok)
	}
	if _, ok := c.SessionSnapshot("missing"); ok {
		t.Fatal("SessionSnapshot returned a snapshot for an unknown session")
	}
}

func TestNilCollectorAndOrNopDiscardRecords(t *testing.T) {
	var nilCollector *metrics.Collector
	rec := metrics.OrNop(nilCollector)
	ctx := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1"})
	rec.RecordCall(ctx, metrics.CallRecord{PromptTokens: 10})
	rec.RecordRetry(ctx, metrics.RetryRecord{Attempt: 1})
	rec.RecordFailover(ctx, metrics.FailoverRecord{Reason: "rate_limit"})
	rec.RecordCompaction(ctx, metrics.CompactionRecord{TokensBefore: 10})
	rec.RecordToolCall(ctx, metrics.ToolRecord{Name: "read_file"})
	rec.RecordCacheTransition(ctx, metrics.CacheTransition{Kind: "warm_hit"})
	if got := nilCollector.Snapshot(); len(got.Counters) != 0 || got.Totals.Calls != 0 {
		t.Fatalf("nil collector snapshot = %+v, want empty", got)
	}
	if _, ok := nilCollector.RunSnapshot("run-1"); ok {
		t.Fatal("nil collector reported a run snapshot")
	}
	if _, ok := nilCollector.SessionSnapshot("sess-1"); ok {
		t.Fatal("nil collector reported a session snapshot")
	}
	metrics.OrNop(nil).RecordCall(ctx, metrics.CallRecord{PromptTokens: 10})
}

func TestEventsRetainsNewestInOrderAndFiltersByScope(t *testing.T) {
	clock := func() time.Time { return time.Unix(1700000000, 0) }
	c := metrics.NewCollector(metrics.WithMaxEvents(3), metrics.WithClock(clock))
	first := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-a"})
	second := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-2", SessionID: "sess-b"})
	c.RecordCall(first, metrics.CallRecord{PromptTokens: 1})
	c.RecordRetry(first, metrics.RetryRecord{Attempt: 1})
	c.RecordCall(second, metrics.CallRecord{PromptTokens: 2})
	c.RecordToolCall(second, metrics.ToolRecord{Name: "bash"})

	all := c.Events(metrics.CallScope{})
	if len(all) != 3 {
		t.Fatalf("Events retained %d envelopes, want 3 after evicting the oldest", len(all))
	}
	if all[0].Kind != "retry" || all[1].Kind != "call" || all[2].Kind != "tool" {
		t.Fatalf("Events kinds = %s, %s, %s; want retry, call, tool in insertion order", all[0].Kind, all[1].Kind, all[2].Kind)
	}
	byRun := c.Events(metrics.CallScope{RunID: "run-2"})
	if len(byRun) != 2 || byRun[0].Scope.RunID != "run-2" || byRun[1].Scope.RunID != "run-2" {
		t.Fatalf("Events(run-2) = %+v, want only the two run-2 envelopes", byRun)
	}
	bySession := c.Events(metrics.CallScope{SessionID: "sess-a"})
	if len(bySession) != 1 || bySession[0].Kind != "retry" {
		t.Fatalf("Events(sess-a) = %+v, want the one retained sess-a retry", bySession)
	}
}

func TestRunAndSessionIDsReturnCopies(t *testing.T) {
	c := metrics.NewCollector()
	ctx := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-1"})
	c.RecordCall(ctx, metrics.CallRecord{PromptTokens: 1})
	runs := c.RunIDs()
	runs[0] = "mutated"
	if got := c.RunIDs(); len(got) != 1 || got[0] != "run-1" {
		t.Fatalf("RunIDs = %v, want [run-1] unaffected by mutating the copy", got)
	}
	sessions := c.SessionIDs()
	sessions[0] = "mutated"
	if got := c.SessionIDs(); len(got) != 1 || got[0] != "sess-1" {
		t.Fatalf("SessionIDs = %v, want [sess-1] unaffected by mutating the copy", got)
	}
	var nilCollector *metrics.Collector
	if nilCollector.Events(metrics.CallScope{}) != nil || nilCollector.RunIDs() != nil || nilCollector.SessionIDs() != nil {
		t.Fatal("nil collector returned events or ids")
	}
}

func TestReplayReproducesCollectorSnapshotWithoutPriceLookup(t *testing.T) {
	pricing := stubPricing{info: map[string]spec.ModelInfo{
		"anthropic/claude-sonnet-4": {CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75, ContextWindow: 200_000},
	}}
	c := metrics.NewCollector(metrics.WithPricing(pricing))
	ctx := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-1", Stage: "implement"})
	c.RecordCall(ctx, metrics.CallRecord{
		Provider: "anthropic", RequestModel: "claude-sonnet-4", PromptTokens: 1000, CompletionTokens: 200,
		CacheReadTokens: 400, Duration: 2 * time.Second, TTFT: 500 * time.Millisecond,
	})
	c.RecordRetry(ctx, metrics.RetryRecord{Provider: "anthropic", RequestModel: "claude-sonnet-4", Reason: "rate_limit_429", Attempt: 1, WaitDuration: time.Second})
	c.RecordFailover(ctx, metrics.FailoverRecord{FromProvider: "anthropic", FromModel: "claude-sonnet-4", Reason: "server_5xx"})
	c.RecordCompaction(ctx, metrics.CompactionRecord{Trigger: "overflow", TokensBefore: 900, TokensAfter: 300})
	c.RecordToolCall(ctx, metrics.ToolRecord{Name: "bash", Status: "error", Duration: 50 * time.Millisecond, ResultBytes: 512})
	c.RecordCacheTransition(ctx, metrics.CacheTransition{Kind: "warm_hit"})

	live := c.Snapshot()
	replayed := metrics.Replay(c.Events(metrics.CallScope{}))
	if !reflect.DeepEqual(replayed.Counters, live.Counters) {
		t.Fatalf("replayed counters = %+v, want the collector's %+v", replayed.Counters, live.Counters)
	}
	if !reflect.DeepEqual(replayed.Histograms, live.Histograms) {
		t.Fatalf("replayed histograms = %+v, want the collector's %+v", replayed.Histograms, live.Histograms)
	}
	if !reflect.DeepEqual(replayed.Totals, live.Totals) {
		t.Fatalf("replayed totals = %+v, want the collector's %+v", replayed.Totals, live.Totals)
	}
	if replayed.Totals.Cost.Total <= 0 {
		t.Fatalf("replayed cost total = %v, want the persisted cost kept without re-pricing", replayed.Totals.Cost.Total)
	}
}

func TestReplaySkipsUnknownKindsAndMalformedPayloads(t *testing.T) {
	replayed := metrics.Replay([]metrics.Envelope{
		{Kind: "unknown", Data: json.RawMessage(`{}`)},
		{Kind: "call", Data: json.RawMessage(`not json`)},
		{Kind: "call", Data: json.RawMessage(`{"promptTokens":100,"completionTokens":20,"duration":1000000000}`)},
	})
	if replayed.Totals.Calls != 1 || replayed.Totals.PromptTokens != 100 {
		t.Fatalf("replayed totals = %+v, want only the well-formed call counted", replayed.Totals)
	}
}

func TestExtractCallSamplesReturnsChronologicalCallPoints(t *testing.T) {
	base := time.Unix(1700000000, 0)
	later := metrics.NewCollector(metrics.WithClock(func() time.Time { return base.Add(5 * time.Second) }))
	later.RecordCall(context.Background(), metrics.CallRecord{PromptTokens: 500, ContextWindow: 1000, Duration: time.Second, TTFT: 200 * time.Millisecond})
	later.RecordToolCall(context.Background(), metrics.ToolRecord{Name: "bash"})
	earlier := metrics.NewCollector(metrics.WithClock(func() time.Time { return base }))
	earlier.RecordCall(context.Background(), metrics.CallRecord{Error: "boom", PromptTokens: 100, CompletionTokens: 10, Duration: 2 * time.Second})

	envelopes := append(later.Events(metrics.CallScope{}), earlier.Events(metrics.CallScope{})...)
	samples := metrics.ExtractCallSamples(envelopes)
	if len(samples) != 2 {
		t.Fatalf("ExtractCallSamples returned %d samples, want the 2 call envelopes", len(samples))
	}
	if !samples[0].Timestamp.Equal(base) || !samples[0].Failed || samples[0].PromptTokens != 100 {
		t.Fatalf("first sample = %+v, want the earlier failed call", samples[0])
	}
	if samples[1].Timestamp.Before(samples[0].Timestamp) {
		t.Fatalf("samples are not chronological: %v then %v", samples[0].Timestamp, samples[1].Timestamp)
	}
	if !closeTo(samples[1].ContextFillRatio, 0.5) || samples[1].Duration != time.Second {
		t.Fatalf("second sample = %+v, want fill ratio 0.5 and a 1s duration", samples[1])
	}
}

func TestConcurrentRecordAndSnapshot(t *testing.T) {
	sink := &mockSink{}
	writer := &recordingWriter{}
	c := metrics.NewCollector(metrics.WithSink(sink), metrics.WithRunWriter(writer))
	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := metrics.WithScope(context.Background(), metrics.CallScope{
				RunID: "run-1", SessionID: "sess-" + string(rune('a'+worker)), Stage: "execute", Role: "implementer",
			})
			for i := range 50 {
				c.RecordCall(ctx, metrics.CallRecord{
					Provider: "openai", RequestModel: "gpt-5", PromptTokens: 100, CompletionTokens: 20,
					CacheReadTokens: 40, Duration: time.Second, TTFT: 100 * time.Millisecond,
				})
				c.RecordRetry(ctx, metrics.RetryRecord{Reason: "rate_limit_429", Attempt: i, WaitDuration: time.Second})
				c.RecordToolCall(ctx, metrics.ToolRecord{Name: "read_file", Status: "ok", Duration: time.Millisecond, ResultBytes: 32})
				c.RecordCompaction(ctx, metrics.CompactionRecord{Trigger: "overflow", TokensBefore: 100, TokensAfter: 40})
				c.RecordCacheTransition(ctx, metrics.CacheTransition{Kind: "warm_hit"})
				c.RecordFailover(ctx, metrics.FailoverRecord{FromProvider: "openai", FromModel: "gpt-5", ToModel: "gpt-5-mini", Reason: "server_5xx"})
				_ = c.Snapshot()
				_, _ = c.RunSnapshot("run-1")
				_, _ = c.SessionSnapshot("sess-a")
				_ = c.RunIDs()
				_ = c.SessionIDs()
				_ = c.Events(metrics.CallScope{})
			}
		}()
	}
	wg.Wait()

	totals := c.Snapshot().Totals
	if totals.Calls != 200 || totals.Retries != 200 || totals.ToolCalls != 200 || totals.Compactions != 200 {
		t.Fatalf("totals after concurrent writes = calls %d retries %d tools %d compactions %d, want 200 each", totals.Calls, totals.Retries, totals.ToolCalls, totals.Compactions)
	}
	if totals.Failovers != 200 || totals.CacheWarmHit != 200 || totals.CacheReadTokens != 8000 {
		t.Fatalf("totals = failovers %d warm hits %d cache reads %d, want 200, 200, 8000", totals.Failovers, totals.CacheWarmHit, totals.CacheReadTokens)
	}
	run, ok := c.RunSnapshot("run-1")
	if !ok || run.Calls != 200 {
		t.Fatalf("run-1 = (%+v, %v), want 200 calls", run, ok)
	}
}
