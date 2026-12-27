package metrics

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	defaultMaxScopes = 256
	defaultMaxEvents = 256
	// tokenTypeInput is the uncached share of PromptTokens, so input, cache_read
	// and cache_write add up to the prompt without double counting.
	tokenTypeInput        = "input"
	tokenTypeOutput       = "output"
	tokenTypeCacheRead    = "cache_read"
	tokenTypeCacheWrite   = "cache_write"
	tokenTypeCacheWrite5m = "cache_write_5m"
	tokenTypeCacheWrite1h = "cache_write_1h"
	tokenTypeReasoning    = "reasoning"
	tokenTypeWasted       = "wasted"

	costUncachedInput = "uncached_input"
	costCacheRead     = "cache_read"
	costCacheWrite    = "cache_write"
	costOutput        = "output"
	costWasted        = "wasted"

	contextSystem      = "system"
	contextSchemas     = "schemas"
	contextDialogue    = "dialogue"
	contextToolResults = "tool_results"

	perMillion = 1_000_000.0

	kindRunInfo = "run_info"
)

// Tool call statuses.
const (
	ToolOK     = "ok"
	ToolError  = "error"
	ToolDenied = "denied"
)

// Option configures a Collector.
type Option func(*Collector)

// WithPricing sets the model info lookup used to estimate USD cost. Without it
// every cost stays zero while raw token counts are still recorded.
func WithPricing(pricing spec.ModelInfoer) Option {
	return func(c *Collector) { c.pricing = pricing }
}

// WithSink forwards emitted series to an external sink.
func WithSink(sink Sink) Option {
	return func(c *Collector) { c.sink = sink }
}

// WithRunWriter persists the records of a run or a session; those of a
// session outside a run go with an empty run id.
func WithRunWriter(w RunWriter) Option {
	return func(c *Collector) { c.writer = w }
}

// WithClock overrides the timestamp source, for deterministic tests.
func WithClock(clock func() time.Time) Option {
	return func(c *Collector) {
		if clock != nil {
			c.clock = clock
		}
	}
}

// WithMaxScopes caps how many run and session snapshots are retained; the
// oldest is evicted first while aggregate totals stay exact.
func WithMaxScopes(n int) Option {
	return func(c *Collector) {
		if n > 0 {
			c.maxScopes = n
		}
	}
}

// WithMaxEvents caps how many recent envelopes are retained for the live
// time-series views; the oldest is evicted first.
func WithMaxEvents(n int) Option {
	return func(c *Collector) {
		if n > 0 {
			c.maxEvents = n
		}
	}
}

type counterKey struct {
	name  string
	attrs Attrs
}

type histKey struct {
	name  string
	attrs Attrs
}

type gaugeKey struct {
	name  string
	attrs Attrs
}

// seriesSink writes the collector's own series maps, so one emit path serves
// both the in-memory aggregates and an external Sink.
type seriesSink struct {
	counters   map[counterKey]float64
	histograms map[histKey]HistogramSummary
	gauges     map[gaugeKey]float64
}

func (s seriesSink) IncCounter(name, _ string, delta float64, attrs Attrs) {
	s.counters[counterKey{name: name, attrs: attrs}] += delta
}

func (s seriesSink) ObserveHistogram(name, _ string, value float64, attrs Attrs) {
	key := histKey{name: name, attrs: attrs}
	summary, seen := s.histograms[key]
	if !seen {
		summary = HistogramSummary{Min: value, Max: value}
	}
	summary.Count++
	summary.Sum += value
	summary.Min = min(summary.Min, value)
	summary.Max = max(summary.Max, value)
	s.histograms[key] = summary
}

func (s seriesSink) SetGauge(name, _ string, value float64, attrs Attrs) {
	s.gauges[gaugeKey{name: name, attrs: attrs}] = value
}

// Collector aggregates records in memory and optionally forwards them to a Sink
// and a per-run RunWriter. It is safe for concurrent use.
type Collector struct {
	pricing   spec.ModelInfoer
	sink      Sink
	writer    RunWriter
	clock     func() time.Time
	maxScopes int
	maxEvents int

	mu         sync.RWMutex
	counters   map[counterKey]float64
	histograms map[histKey]HistogramSummary
	gauges     map[gaugeKey]float64
	totals     ScopeSnapshot
	runs       map[string]*ScopeSnapshot
	runOrder   []string
	sessions   map[string]*ScopeSnapshot
	sessOrder  []string
	events     []Envelope
	// evHead is the ring slot holding the oldest retained envelope once full.
	evHead int
	// lastModel is the model of the last call of each session or worker, which
	// made the tool calls and drew the events that follow it.
	lastModel map[string]modelRef
	units     map[unitKey]*unitProgress
}

type modelRef struct{ provider, model string }

// maxLastModels bounds lastModel; it is cleared when full, which only costs a
// tool call recorded before its session's next model call its model.
const maxLastModels = 1024

// NewCollector builds a Collector with the given options.
func NewCollector(opts ...Option) *Collector {
	c := &Collector{
		clock:      time.Now,
		maxScopes:  defaultMaxScopes,
		maxEvents:  defaultMaxEvents,
		counters:   map[counterKey]float64{},
		histograms: map[histKey]HistogramSummary{},
		gauges:     map[gaugeKey]float64{},
		runs:       map[string]*ScopeSnapshot{},
		sessions:   map[string]*ScopeSnapshot{},
		lastModel:  map[string]modelRef{},
		units:      map[unitKey]*unitProgress{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Collector) now() time.Time {
	if c.clock == nil {
		return time.Now()
	}
	return c.clock()
}

// record applies update to the aggregate totals and scoped snapshots, retains
// env for time-series reads, emits the series in memory, then forwards them to
// the external sink once unlocked.
func (c *Collector) record(scope CallScope, env Envelope, update func(*ScopeSnapshot), emit func(Sink)) {
	c.mu.Lock()
	update(&c.totals)
	if scope.RunID != "" {
		c.applyScope(c.runs, &c.runOrder, scope.RunID, update)
	}
	if scope.SessionID != "" {
		c.applyScope(c.sessions, &c.sessOrder, scope.SessionID, update)
	}
	c.retain(env)
	emit(seriesSink{counters: c.counters, histograms: c.histograms, gauges: c.gauges})
	c.mu.Unlock()
	if c.sink != nil {
		emit(c.sink)
	}
	if scope.RunID != "" || scope.SessionID != "" {
		c.write(scope.RunID, env)
	}
}

// retain stores env in the bounded ring, overwriting the oldest entry once
// full. Callers hold c.mu.
func (c *Collector) retain(env Envelope) {
	if c.maxEvents <= 0 {
		return
	}
	if len(c.events) < c.maxEvents {
		c.events = append(c.events, env)
		return
	}
	c.events[c.evHead] = env
	c.evHead = (c.evHead + 1) % c.maxEvents
}

// RecordCall records one completed or failed model call.
func (c *Collector) RecordCall(ctx context.Context, r CallRecord) {
	if c == nil {
		return
	}
	scope := ScopeFromContext(ctx)
	model, priced := c.modelInfo(r.Provider, r.RequestModel)
	var breakdown spec.CostBreakdown
	if priced {
		breakdown = estimateCallCost(model, r)
		r.Cost = breakdown
		if r.Error != "" || r.WastedTokens > 0 {
			// Wasted tokens were sent before the failure, so they are charged at
			// the input rate rather than the output rate.
			r.WastedCostUSD = float64(max(r.WastedTokens, 0)) * model.CostIn / perMillion
		}
	}
	contextWindow := r.ContextWindow
	if contextWindow <= 0 && priced {
		contextWindow = model.ContextWindow
	}
	r.ContextWindow = contextWindow
	var fillRatio float64
	if contextWindow > 0 {
		fillRatio = float64(max(r.PromptTokens, 0)) / float64(contextWindow)
	}
	var tpot float64
	if r.TTFT > 0 && r.Duration > r.TTFT && r.CompletionTokens > 0 {
		tpot = (r.Duration - r.TTFT).Seconds() / float64(r.CompletionTokens)
	}
	c.noteModel(scope, r.Provider, r.RequestModel)
	now := c.now()
	c.track(scope, now, func(p *unitProgress) { p.costUSD += r.Cost.Total })
	attrs := callAttrs(r, scope)
	env := envelope("call", scope, now, r)
	c.record(scope, env, func(s *ScopeSnapshot) {
		addCall(s, r, breakdown, r.WastedCostUSD, fillRatio)
	}, func(s Sink) {
		emitCall(s, r, attrs, breakdown, r.WastedCostUSD, fillRatio, tpot)
	})
}

func estimateCallCost(model spec.ModelInfo, r CallRecord) spec.CostBreakdown {
	return model.EstimateCostBreakdown(r.PromptTokens, r.CompletionTokens, r.CacheReadTokens, r.CacheWriteTokens, r.CacheWrite5mTokens, r.CacheWrite1hTokens)
}

func (c *Collector) EstimateCallCost(r CallRecord) (spec.CostBreakdown, bool) {
	if c == nil {
		return spec.CostBreakdown{}, false
	}
	model, priced := c.modelInfo(r.Provider, r.RequestModel)
	if !priced {
		return spec.CostBreakdown{}, false
	}
	return estimateCallCost(model, r), true
}

func (c *Collector) modelInfo(provider, model string) (spec.ModelInfo, bool) {
	if c.pricing == nil {
		return spec.ModelInfo{}, false
	}
	return c.pricing.Info(provider, model)
}

// RecordRetry records one retry of a model call.
func (c *Collector) RecordRetry(ctx context.Context, r RetryRecord) {
	if c == nil {
		return
	}
	scope := ScopeFromContext(ctx)
	attrs := Attrs{Provider: r.Provider, RequestModel: r.RequestModel, RetryReason: r.Reason, Stage: scope.Stage, Role: scope.Role}
	env := envelope("retry", scope, c.now(), r)
	c.record(scope, env, func(s *ScopeSnapshot) {
		s.Retries++
		s.TotalRetryWait += r.WaitDuration
	}, func(s Sink) {
		s.IncCounter(NameRetries, "{retry}", 1, attrs)
		s.ObserveHistogram(NameRetryWaitDuration, "s", r.WaitDuration.Seconds(), attrs)
	})
}

// RecordFailover records one switch from a failed model to a fallback.
func (c *Collector) RecordFailover(ctx context.Context, r FailoverRecord) {
	if c == nil {
		return
	}
	scope := ScopeFromContext(ctx)
	attrs := Attrs{Provider: r.FromProvider, RequestModel: r.FromModel, RetryReason: r.Reason, Stage: scope.Stage, Role: scope.Role}
	env := envelope("failover", scope, c.now(), r)
	c.record(scope, env, func(s *ScopeSnapshot) {
		s.Failovers++
	}, func(s Sink) {
		s.IncCounter(NameFailovers, "{failover}", 1, attrs)
	})
}

// RecordCompaction records one history compaction and the tokens saved.
func (c *Collector) RecordCompaction(ctx context.Context, r CompactionRecord) {
	if c == nil {
		return
	}
	scope := ScopeFromContext(ctx)
	attrs := Attrs{CompactionTrigger: r.Trigger, Stage: scope.Stage, Role: scope.Role}
	saved := r.TokensSaved
	if saved <= 0 {
		saved = max(r.TokensBefore-r.TokensAfter, 0)
		r.TokensSaved = saved
	}
	now := c.now()
	c.track(scope, now, func(p *unitProgress) { p.compactions[conversationOf(scope)]++ })
	env := envelope("compaction", scope, now, r)
	c.record(scope, env, func(s *ScopeSnapshot) {
		s.Compactions++
		s.CompactionTokensSaved += saved
	}, func(s Sink) {
		s.IncCounter(NameCompactions, "{compaction}", 1, attrs)
		s.IncCounter(NameCompactionTokens, "{token}", float64(saved), attrs)
	})
}

// RecordToolCall records one tool call, its duration and the bytes it returned.
func (c *Collector) RecordToolCall(ctx context.Context, r ToolRecord) {
	if c == nil {
		return
	}
	scope := ScopeFromContext(ctx)
	if r.Model == "" {
		r.Provider, r.Model = c.modelOf(scope)
	}
	r.fillSkill()
	now := c.now()
	c.track(scope, now, func(p *unitProgress) { p.noteTool(scope, now, &r) })
	env := envelope("tool", scope, now, r)
	c.record(scope, env, func(s *ScopeSnapshot) {
		addTool(s, r)
	}, func(s Sink) {
		emitTool(s, r, scope)
	})
}

// RecordEvent records one thing the harness observed of a model's work.
func (c *Collector) RecordEvent(ctx context.Context, r HarnessEvent) {
	if c == nil || r.Kind == "" {
		return
	}
	scope := ScopeFromContext(ctx)
	if r.Model == "" {
		r.Provider, r.Model = c.modelOf(scope)
	}
	now := c.now()
	c.track(scope, now, func(p *unitProgress) { p.noteEvent(&r) })
	if r.Kind == EventRunFinished {
		c.forget(scope)
	}
	env := envelope("event", scope, now, r)
	c.record(scope, env, func(s *ScopeSnapshot) {
		s.HarnessEvents++
	}, func(s Sink) {
		emitEvent(s, r, scope)
	})
}

// RecordRunInfo records the environment of the run or session in ctx. It adds
// to no series: it is the key the insights split every other record by.
func (c *Collector) RecordRunInfo(ctx context.Context, r RunInfo) {
	if c == nil {
		return
	}
	scope := ScopeFromContext(ctx)
	now := c.now()
	c.track(scope, now, func(*unitProgress) {})
	env := envelope(kindRunInfo, scope, now, r)
	c.record(scope, env, func(*ScopeSnapshot) {}, func(Sink) {})
}

// modelKey is whose model a scope's records belong to: its session, or for a
// worker without one, the worker's run, stage and role.
func modelKey(scope CallScope) string {
	if scope.SessionID != "" {
		return "s/" + scope.SessionID
	}
	return "w/" + scope.RunID + "/" + scope.Stage + "/" + scope.Role
}

func (c *Collector) noteModel(scope CallScope, provider, model string) {
	if model == "" {
		return
	}
	c.mu.Lock()
	if len(c.lastModel) >= maxLastModels {
		clear(c.lastModel)
	}
	c.lastModel[modelKey(scope)] = modelRef{provider: provider, model: model}
	c.mu.Unlock()
}

func (c *Collector) modelOf(scope CallScope) (string, string) {
	c.mu.RLock()
	ref := c.lastModel[modelKey(scope)]
	c.mu.RUnlock()
	return ref.provider, ref.model
}

// Some old read_skill records lack the skill name, especially reference
// files. Preserve the read without guessing which skill it belonged to.
func (r *ToolRecord) fillSkill() {
	if r.Skill == "" && r.Name == "read_skill" {
		r.Skill = UnknownLabel
	}
}

// Older records omitted the status on success.
func (r ToolRecord) skillRead() bool {
	return r.Skill != "" && (r.Status == ToolOK || r.Status == "")
}

func addTool(s *ScopeSnapshot, r ToolRecord) {
	s.ToolCalls++
	switch r.Status {
	case ToolError:
		s.ToolErrors++
	case ToolDenied:
		s.ToolDenied++
	}
	s.ToolResultBytes += r.ResultBytes
	s.TotalToolDuration += r.Duration
	if r.skillRead() {
		s.SkillReads++
	}
}

func emitTool(s Sink, r ToolRecord, scope CallScope) {
	attrs := Attrs{Stage: scope.Stage, Role: scope.Role, ToolStatus: r.Status}
	s.ObserveHistogram(NameToolResultBytes, "By", float64(r.ResultBytes), attrs)
	s.ObserveHistogram(NameToolDuration, "s", r.Duration.Seconds(), attrs)
	attrs.Provider, attrs.RequestModel, attrs.ToolName = r.Provider, r.Model, r.Name
	s.IncCounter(NameToolCalls, unitCall, 1, attrs)
	if r.skillRead() {
		s.IncCounter(NameSkillReads, "{read}", 1, Attrs{Provider: r.Provider, RequestModel: r.Model, Skill: r.Skill, Stage: scope.Stage, Role: scope.Role})
	}
	progress := Attrs{ToolClass: ToolClass(r.Name), Stage: scope.Stage, Role: scope.Role}
	if r.Phase != "" {
		discovery := progress
		discovery.Outcome = r.Phase
		s.IncCounter(NameDiscoveryCalls, unitCall, 1, discovery)
	}
	if r.Repeat != "" {
		repeated := progress
		repeated.Outcome = r.Repeat
		s.IncCounter(NameRepeatedCalls, unitCall, 1, repeated)
	}
	if r.FirstEdit {
		s.ObserveHistogram(NameTimeToFirstEdit, "s", r.SinceStart.Seconds(), Attrs{Stage: scope.Stage, Role: scope.Role})
	}
}

func emitEvent(s Sink, r HarnessEvent, scope CallScope) {
	s.IncCounter(NameHarnessEvents, "{event}", 1, Attrs{
		Provider: r.Provider, RequestModel: r.Model, EventKind: r.Kind, EventSubject: r.Subject,
		Stage: scope.Stage, Role: scope.Role,
	})
	if r.Verification != "" {
		s.IncCounter(NameVerification, "{handoff}", 1, Attrs{Outcome: r.Verification, Stage: scope.Stage, Role: scope.Role})
	}
	if r.Recovered {
		s.IncCounter(NameRecoveries, "{run}", 1, Attrs{Outcome: r.Subject})
	}
	if r.CostUSD > 0 {
		s.ObserveHistogram(NameTaskCost, "USD", r.CostUSD, Attrs{Outcome: r.Subject})
	}
}

// RecordCacheTransition records one change in prompt cache state.
func (c *Collector) RecordCacheTransition(ctx context.Context, r CacheTransition) {
	if c == nil {
		return
	}
	scope := ScopeFromContext(ctx)
	attrs := Attrs{Provider: r.Provider, RequestModel: r.RequestModel, CacheTransition: r.Kind}
	env := envelope("cache_transition", scope, c.now(), r)
	c.record(scope, env, func(s *ScopeSnapshot) {
		switch r.Kind {
		case "cold_to_warm":
			s.CacheColdToWarm++
		case "warm_hit":
			s.CacheWarmHit++
		case "warm_to_cold":
			s.CacheWarmToCold++
		}
	}, func(s Sink) {
		s.IncCounter(NameCacheTransitions, "{transition}", 1, attrs)
	})
}

// Snapshot returns the current aggregate series and totals.
func (c *Collector) Snapshot() MetricsSnapshot {
	if c == nil {
		return MetricsSnapshot{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return finalizeSnapshot(c.counters, c.histograms, c.gauges, c.totals)
}

// finalizeSnapshot turns the collector's raw series maps and totals into the
// sorted snapshot both Snapshot and Replay return.
func finalizeSnapshot(counters map[counterKey]float64, histograms map[histKey]HistogramSummary, gauges map[gaugeKey]float64, totals ScopeSnapshot) MetricsSnapshot {
	out := MetricsSnapshot{
		Counters:   make([]CounterSeries, 0, len(counters)),
		Histograms: make([]HistogramSeries, 0, len(histograms)),
		Gauges:     make([]GaugeSeries, 0, len(gauges)),
		Totals:     finalized(totals),
	}
	for key, value := range counters {
		out.Counters = append(out.Counters, CounterSeries{Name: key.name, Unit: unitFor(key.name), Attrs: key.attrs, Value: value})
	}
	for key, summary := range histograms {
		out.Histograms = append(out.Histograms, HistogramSeries{Name: key.name, Unit: unitFor(key.name), Attrs: key.attrs, Summary: summary})
	}
	for key, value := range gauges {
		out.Gauges = append(out.Gauges, GaugeSeries{Name: key.name, Unit: unitFor(key.name), Attrs: key.attrs, Value: value})
	}
	slices.SortFunc(out.Counters, func(a, b CounterSeries) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), compareAttrs(a.Attrs, b.Attrs))
	})
	slices.SortFunc(out.Histograms, func(a, b HistogramSeries) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), compareAttrs(a.Attrs, b.Attrs))
	})
	slices.SortFunc(out.Gauges, func(a, b GaugeSeries) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), compareAttrs(a.Attrs, b.Attrs))
	})
	return out
}

func compareAttrs(a, b Attrs) int {
	return cmp.Or(
		strings.Compare(a.Provider, b.Provider),
		strings.Compare(a.RequestModel, b.RequestModel),
		strings.Compare(a.ResponseModel, b.ResponseModel),
		strings.Compare(a.Operation, b.Operation),
		strings.Compare(a.Stage, b.Stage),
		strings.Compare(a.Role, b.Role),
		strings.Compare(a.FinishReason, b.FinishReason),
		strings.Compare(a.ServiceTier, b.ServiceTier),
		strings.Compare(a.TokenType, b.TokenType),
		strings.Compare(a.CostComponent, b.CostComponent),
		strings.Compare(a.RetryReason, b.RetryReason),
		strings.Compare(a.CompactionTrigger, b.CompactionTrigger),
		strings.Compare(a.CacheTransition, b.CacheTransition),
		strings.Compare(a.ToolStatus, b.ToolStatus),
		strings.Compare(a.ToolName, b.ToolName),
		strings.Compare(a.Skill, b.Skill),
		strings.Compare(a.EventKind, b.EventKind),
		strings.Compare(a.EventSubject, b.EventSubject),
		strings.Compare(a.ToolClass, b.ToolClass),
		strings.Compare(a.Outcome, b.Outcome),
		strings.Compare(a.ContextPart, b.ContextPart),
	)
}

// RunSnapshot returns the per-run totals, if the run is still retained.
func (c *Collector) RunSnapshot(runID string) (ScopeSnapshot, bool) {
	if c == nil {
		return ScopeSnapshot{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.runs[runID]
	if !ok {
		return ScopeSnapshot{}, false
	}
	return finalized(*s), true
}

// SessionSnapshot returns the per-session totals, if the session is retained.
func (c *Collector) SessionSnapshot(sessionID string) (ScopeSnapshot, bool) {
	if c == nil {
		return ScopeSnapshot{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.sessions[sessionID]
	if !ok {
		return ScopeSnapshot{}, false
	}
	return finalized(*s), true
}

// RunIDs returns the retained run ids, oldest first, as a copy.
func (c *Collector) RunIDs() []string {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]string(nil), c.runOrder...)
}

// SessionIDs returns the retained session ids, oldest first, as a copy.
func (c *Collector) SessionIDs() []string {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]string(nil), c.sessOrder...)
}

// Events returns a copy of the retained envelopes matching the non-empty
// scope fields; an empty scope matches all retained envelopes.
func (c *Collector) Events(scope CallScope) []Envelope {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Envelope, 0, len(c.events))
	start := 0
	if len(c.events) == c.maxEvents && c.maxEvents > 0 {
		start = c.evHead
	}
	for i := range c.events {
		env := c.events[(start+i)%len(c.events)]
		if scope.RunID != "" && env.Scope.RunID != scope.RunID {
			continue
		}
		if scope.SessionID != "" && env.Scope.SessionID != scope.SessionID {
			continue
		}
		out = append(out, env)
	}
	return out
}

func (c *Collector) applyScope(store map[string]*ScopeSnapshot, order *[]string, id string, apply func(*ScopeSnapshot)) {
	s, ok := store[id]
	if !ok {
		if len(*order) >= c.maxScopes {
			oldest := (*order)[0]
			(*order)[0] = ""
			*order = (*order)[1:]
			delete(store, oldest)
		}
		s = &ScopeSnapshot{}
		store[id] = s
		*order = append(*order, id)
	}
	apply(s)
}

func (c *Collector) write(runID string, env Envelope) {
	if c.writer == nil {
		return
	}
	// Persistence is best-effort telemetry: a failing writer must never drop the
	// in-memory metrics, so its error only logs at debug level.
	if err := c.writer.AppendMetric(runID, env); err != nil {
		slog.Debug("metrics: persist record", "runId", runID, "error", err)
	}
}

func callAttrs(r CallRecord, scope CallScope) Attrs {
	return Attrs{
		Provider: r.Provider, RequestModel: r.RequestModel, ResponseModel: r.ResponseModel,
		Operation: scope.Operation, Stage: scope.Stage, Role: scope.Role,
		FinishReason: r.FinishReason, ServiceTier: r.ServiceTier,
	}
}

func uncachedInput(r CallRecord) int64 {
	// Callers may supply only the 5m/1h tier counts without the untiered total.
	writes := max(max(r.CacheWriteTokens, 0), max(r.CacheWrite5mTokens, 0)+max(r.CacheWrite1hTokens, 0))
	reads := max(r.CacheReadTokens, 0)
	return max(r.PromptTokens-reads-writes, 0)
}

func addCall(s *ScopeSnapshot, r CallRecord, cost spec.CostBreakdown, wastedCost, fillRatio float64) {
	s.Calls++
	s.Turns++
	if r.Error != "" {
		s.FailedCalls++
	}
	s.PromptTokens += max(r.PromptTokens, 0)
	s.UncachedInputTokens += uncachedInput(r)
	s.CompletionTokens += max(r.CompletionTokens, 0)
	s.ReasoningTokens += max(r.ReasoningTokens, 0)
	s.CacheReadTokens += max(r.CacheReadTokens, 0)
	s.CacheWriteTokens += max(r.CacheWriteTokens, 0)
	s.CacheWrite5mTokens += max(r.CacheWrite5mTokens, 0)
	s.CacheWrite1hTokens += max(r.CacheWrite1hTokens, 0)
	s.WastedTokens += max(r.WastedTokens, 0)
	s.Cost.UncachedInput += cost.UncachedInput
	s.Cost.CacheRead += cost.CacheRead
	s.Cost.CacheWrite += cost.CacheWrite
	s.Cost.Output += cost.Output
	s.Cost.Total += cost.Total
	s.Cost.CacheSavings += cost.CacheSavings
	s.WastedCostUSD += wastedCost
	s.TotalDuration += r.Duration
	if r.TTFT > 0 {
		s.TotalTTFT += r.TTFT
		s.TTFTCount++
	}
	s.PeakContextTokens = max(s.PeakContextTokens, max(r.PromptTokens, 0))
	if fillRatio > 0 {
		s.contextFillSum += fillRatio
		s.contextFillCount++
	}
}

func finalized(s ScopeSnapshot) ScopeSnapshot {
	if s.PromptTokens > 0 {
		s.CacheHitRatio = float64(s.CacheReadTokens) / float64(s.PromptTokens)
		s.UncachedInputRatio = float64(s.UncachedInputTokens) / float64(s.PromptTokens)
	}
	if s.CompletionTokens > 0 {
		s.ReasoningRatio = float64(s.ReasoningTokens) / float64(s.CompletionTokens)
	}
	if s.contextFillCount > 0 {
		s.AvgContextFillRatio = s.contextFillSum / float64(s.contextFillCount)
	}
	if seconds := s.TotalDuration.Seconds(); seconds > 0 {
		s.TokensPerSecond = float64(s.CompletionTokens) / seconds
	}
	return s
}

func emitCall(s Sink, r CallRecord, base Attrs, cost spec.CostBreakdown, wastedCost, fillRatio, tpot float64) {
	emitTokens := func(tokenType string, value int64) {
		if value <= 0 {
			return
		}
		attrs := base
		attrs.TokenType = tokenType
		s.IncCounter(NameTokenUsage, "{token}", float64(value), attrs)
	}
	emitTokens(tokenTypeInput, uncachedInput(r))
	emitTokens(tokenTypeOutput, r.CompletionTokens)
	emitTokens(tokenTypeCacheRead, r.CacheReadTokens)
	emitTokens(tokenTypeCacheWrite, r.CacheWriteTokens)
	emitTokens(tokenTypeCacheWrite5m, r.CacheWrite5mTokens)
	emitTokens(tokenTypeCacheWrite1h, r.CacheWrite1hTokens)
	emitTokens(tokenTypeReasoning, r.ReasoningTokens)
	emitContext := func(part string, bytes int64) {
		if bytes <= 0 {
			return
		}
		s.IncCounter(NameContextBytes, "By", float64(bytes), Attrs{Stage: base.Stage, Role: base.Role, ContextPart: part})
	}
	emitContext(contextSystem, r.Context.System)
	emitContext(contextSchemas, r.Context.Schemas)
	emitContext(contextDialogue, r.Context.Dialogue)
	emitContext(contextToolResults, r.Context.ToolResults)
	if r.WastedTokens > 0 {
		attrs := base
		attrs.TokenType = tokenTypeWasted
		s.IncCounter(NameWastedTokens, "{token}", float64(r.WastedTokens), attrs)
	}
	emitCost := func(component string, value float64) {
		if value <= 0 {
			return
		}
		attrs := base
		attrs.CostComponent = component
		s.IncCounter(NameCost, "USD", value, attrs)
	}
	emitCost(costUncachedInput, cost.UncachedInput)
	emitCost(costCacheRead, cost.CacheRead)
	emitCost(costCacheWrite, cost.CacheWrite)
	emitCost(costOutput, cost.Output)
	emitCost(costWasted, wastedCost)
	if cost.CacheSavings > 0 {
		s.IncCounter(NameCostCacheSavings, "USD", cost.CacheSavings, base)
	}
	if fillRatio > 0 {
		s.ObserveHistogram(NameContextFillRatio, "1", fillRatio, base)
	}
	s.ObserveHistogram(NameOperationDuration, "s", r.Duration.Seconds(), base)
	if r.TTFT > 0 {
		s.ObserveHistogram(NameTimeToFirstToken, "s", r.TTFT.Seconds(), base)
	}
	if tpot > 0 {
		s.ObserveHistogram(NameTimePerOutputToken, "s", tpot, base)
	}
	turnAttrs := Attrs{Stage: base.Stage, Role: base.Role, FinishReason: base.FinishReason}
	s.IncCounter(NameTurns, "{turn}", 1, turnAttrs)
}
