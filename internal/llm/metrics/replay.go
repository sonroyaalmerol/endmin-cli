package metrics

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"
)

// Replay folds persisted envelopes back into the snapshot the collector would
// have built, without consulting any price table: a call's stored cost is kept
// as it was recorded. Unknown kinds and malformed payloads are skipped.
func Replay(envelopes []Envelope) MetricsSnapshot {
	counters := map[counterKey]float64{}
	histograms := map[histKey]HistogramSummary{}
	gauges := map[gaugeKey]float64{}
	sink := seriesSink{counters: counters, histograms: histograms, gauges: gauges}
	var totals ScopeSnapshot
	for _, env := range envelopes {
		scope := env.Scope
		switch env.Kind {
		case "call":
			var r CallRecord
			if json.Unmarshal(env.Data, &r) != nil {
				continue
			}
			var fillRatio float64
			if r.ContextWindow > 0 {
				fillRatio = float64(max(r.PromptTokens, 0)) / float64(r.ContextWindow)
			}
			var tpot float64
			if r.TTFT > 0 && r.Duration > r.TTFT && r.CompletionTokens > 0 {
				tpot = (r.Duration - r.TTFT).Seconds() / float64(r.CompletionTokens)
			}
			addCall(&totals, r, r.Cost, 0, fillRatio)
			emitCall(sink, r, callAttrs(r, scope), r.Cost, 0, fillRatio, tpot)
		case "retry":
			var r RetryRecord
			if json.Unmarshal(env.Data, &r) != nil {
				continue
			}
			totals.Retries++
			totals.TotalRetryWait += r.WaitDuration
			attrs := Attrs{Provider: r.Provider, RequestModel: r.RequestModel, RetryReason: r.Reason, Stage: scope.Stage, Role: scope.Role}
			sink.IncCounter(NameRetries, "{retry}", 1, attrs)
			sink.ObserveHistogram(NameRetryWaitDuration, "s", r.WaitDuration.Seconds(), attrs)
		case "failover":
			var r FailoverRecord
			if json.Unmarshal(env.Data, &r) != nil {
				continue
			}
			totals.Failovers++
			attrs := Attrs{Provider: r.FromProvider, RequestModel: r.FromModel, RetryReason: r.Reason, Stage: scope.Stage, Role: scope.Role}
			sink.IncCounter(NameFailovers, "{failover}", 1, attrs)
		case "compaction":
			var r CompactionRecord
			if json.Unmarshal(env.Data, &r) != nil {
				continue
			}
			saved := r.TokensSaved
			if saved <= 0 {
				saved = max(r.TokensBefore-r.TokensAfter, 0)
			}
			totals.Compactions++
			totals.CompactionTokensSaved += saved
			attrs := Attrs{CompactionTrigger: r.Trigger, Stage: scope.Stage, Role: scope.Role}
			sink.IncCounter(NameCompactions, "{compaction}", 1, attrs)
			sink.IncCounter(NameCompactionTokens, "{token}", float64(saved), attrs)
		case "tool":
			var r ToolRecord
			if json.Unmarshal(env.Data, &r) != nil {
				continue
			}
			totals.ToolCalls++
			switch r.Status {
			case "error":
				totals.ToolErrors++
			case "denied":
				totals.ToolDenied++
			}
			totals.ToolResultBytes += r.ResultBytes
			totals.TotalToolDuration += r.Duration
			attrs := Attrs{Stage: scope.Stage, Role: scope.Role, ToolStatus: r.Status}
			sink.IncCounter(NameToolCalls, "{call}", 1, attrs)
			sink.ObserveHistogram(NameToolResultBytes, "By", float64(r.ResultBytes), attrs)
			sink.ObserveHistogram(NameToolDuration, "s", r.Duration.Seconds(), attrs)
		case "cache_transition":
			var r CacheTransition
			if json.Unmarshal(env.Data, &r) != nil {
				continue
			}
			switch r.Kind {
			case "cold_to_warm":
				totals.CacheColdToWarm++
			case "warm_hit":
				totals.CacheWarmHit++
			case "warm_to_cold":
				totals.CacheWarmToCold++
			}
			attrs := Attrs{Provider: r.Provider, RequestModel: r.RequestModel, CacheTransition: r.Kind}
			sink.IncCounter(NameCacheTransitions, "{transition}", 1, attrs)
		}
	}
	return finalizeSnapshot(counters, histograms, gauges, totals)
}

// CallSample is one call's point in the per-call time series the metrics view
// plots.
type CallSample struct {
	Timestamp        time.Time
	Provider         string
	Model            string
	PromptTokens     int64
	CompletionTokens int64
	CacheReadTokens  int64
	ContextFillRatio float64
	Duration         time.Duration
	TTFT             time.Duration
	CostUSD          float64
	Failed           bool
}

// ExtractCallSamples returns the call envelopes as samples in chronological
// order; non-call envelopes and malformed payloads are skipped.
func ExtractCallSamples(envelopes []Envelope) []CallSample {
	var samples []CallSample
	for _, env := range envelopes {
		if env.Kind != "call" {
			continue
		}
		var r CallRecord
		if json.Unmarshal(env.Data, &r) != nil {
			continue
		}
		var fillRatio float64
		if r.ContextWindow > 0 {
			fillRatio = float64(max(r.PromptTokens, 0)) / float64(r.ContextWindow)
		}
		samples = append(samples, CallSample{
			Timestamp:        env.Timestamp,
			Provider:         r.Provider,
			Model:            r.RequestModel,
			PromptTokens:     r.PromptTokens,
			CompletionTokens: r.CompletionTokens,
			CacheReadTokens:  r.CacheReadTokens,
			ContextFillRatio: fillRatio,
			Duration:         r.Duration,
			TTFT:             r.TTFT,
			CostUSD:          r.Cost.Total,
			Failed:           r.Error != "",
		})
	}
	slices.SortStableFunc(samples, func(a, b CallSample) int {
		return cmp.Compare(a.Timestamp.UnixNano(), b.Timestamp.UnixNano())
	})
	return samples
}
