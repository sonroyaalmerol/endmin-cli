package metrics

import (
	"context"
	"encoding/json"
	"time"
)

// Recorder is the entry point callers use to report model, retry, compaction,
// tool and cache events. Every method is safe on a nil pointer.
type Recorder interface {
	RecordCall(ctx context.Context, r CallRecord)
	RecordRetry(ctx context.Context, r RetryRecord)
	RecordFailover(ctx context.Context, r FailoverRecord)
	RecordCompaction(ctx context.Context, r CompactionRecord)
	RecordToolCall(ctx context.Context, r ToolRecord)
	RecordCacheTransition(ctx context.Context, r CacheTransition)
	RecordEvent(ctx context.Context, r HarnessEvent)
	RecordRunInfo(ctx context.Context, r RunInfo)
}

// RunWriter persists one envelope for the run named by its scope.
type RunWriter interface {
	AppendMetric(runID string, record Envelope) error
}

type nopRecorder struct{}

func (nopRecorder) RecordCall(context.Context, CallRecord)                 {}
func (nopRecorder) RecordRetry(context.Context, RetryRecord)               {}
func (nopRecorder) RecordFailover(context.Context, FailoverRecord)         {}
func (nopRecorder) RecordCompaction(context.Context, CompactionRecord)     {}
func (nopRecorder) RecordToolCall(context.Context, ToolRecord)             {}
func (nopRecorder) RecordCacheTransition(context.Context, CacheTransition) {}
func (nopRecorder) RecordEvent(context.Context, HarnessEvent)              {}
func (nopRecorder) RecordRunInfo(context.Context, RunInfo)                 {}

var nop Recorder = nopRecorder{}

// Nop returns a Recorder that discards every event, so callers never guard a
// nil recorder at the call site.
func Nop() Recorder { return nop }

// OrNop returns r when it is non-nil, otherwise Nop. A nil *Collector stored in
// the interface still behaves as a no-op because its methods check the receiver.
func OrNop(r Recorder) Recorder {
	if r == nil {
		return nop
	}
	return r
}

func envelope(kind string, scope CallScope, now time.Time, data any) Envelope {
	raw, err := json.Marshal(data)
	if err != nil {
		// Every record struct in this package is plain data, so Marshal cannot
		// fail; an empty object keeps the envelope well-formed if it ever does.
		raw = json.RawMessage("{}")
	}
	return Envelope{Timestamp: now.UTC(), Kind: kind, Scope: scope, Data: raw}
}
