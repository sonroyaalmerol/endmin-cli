package core

import (
	"cmp"
	"context"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

// scopedRecorder files what a runtime records under the workflow run and
// stage the session works in, where the host files its own turns and tools.
// Without it an API runtime's calls carry only the core run, which has no
// stage and no stored metrics, while an agy or acp session's usage, which the
// host records, carries both.
type scopedRecorder struct {
	inner metrics.Recorder
	live  func() metrics.CallScope
}

func (r scopedRecorder) scoped(ctx context.Context) context.Context {
	live := r.live()
	if live.RunID == "" {
		return ctx
	}
	scope := metrics.ScopeFromContext(ctx)
	return metrics.WithScope(ctx, metrics.CallScope{RunID: live.RunID, Stage: cmp.Or(scope.Stage, live.Stage)})
}

func (r scopedRecorder) RecordCall(ctx context.Context, rec metrics.CallRecord) {
	r.inner.RecordCall(r.scoped(ctx), rec)
}

func (r scopedRecorder) RecordRetry(ctx context.Context, rec metrics.RetryRecord) {
	r.inner.RecordRetry(r.scoped(ctx), rec)
}

func (r scopedRecorder) RecordFailover(ctx context.Context, rec metrics.FailoverRecord) {
	r.inner.RecordFailover(r.scoped(ctx), rec)
}

func (r scopedRecorder) RecordCompaction(ctx context.Context, rec metrics.CompactionRecord) {
	r.inner.RecordCompaction(r.scoped(ctx), rec)
}

func (r scopedRecorder) RecordToolCall(ctx context.Context, rec metrics.ToolRecord) {
	r.inner.RecordToolCall(r.scoped(ctx), rec)
}

func (r scopedRecorder) RecordCacheTransition(ctx context.Context, rec metrics.CacheTransition) {
	r.inner.RecordCacheTransition(r.scoped(ctx), rec)
}

func (r scopedRecorder) RecordEvent(ctx context.Context, rec metrics.HarnessEvent) {
	r.inner.RecordEvent(r.scoped(ctx), rec)
}

func (r scopedRecorder) RecordRunInfo(ctx context.Context, rec metrics.RunInfo) {
	r.inner.RecordRunInfo(r.scoped(ctx), rec)
}

// recorder is what the run's runtimes record to: the core's collector, under
// the host's live scope once the host exists.
func (m *runtimeManager) recorder() metrics.Recorder {
	if m.core.metrics == nil {
		return nil
	}
	return scopedRecorder{inner: m.core.metrics, live: m.liveScope}
}

func (m *runtimeManager) liveScope() metrics.CallScope {
	m.mu.Lock()
	live := m.scope
	m.mu.Unlock()
	if live == nil {
		return metrics.CallScope{}
	}
	return live()
}

// setScope names where the run's host files its records.
func (m *runtimeManager) setScope(live func() metrics.CallScope) {
	m.mu.Lock()
	m.scope = live
	m.mu.Unlock()
}
