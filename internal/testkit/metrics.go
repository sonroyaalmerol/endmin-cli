package testkit

import (
	"context"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

// MetricsRecorder captures every metric event a client, loop or failover walk
// emits, with the scope each event was recorded under.
type MetricsRecorder struct {
	mu          sync.Mutex
	calls       []metrics.CallRecord
	retries     []metrics.RetryRecord
	failover    []metrics.FailoverRecord
	compactions []metrics.CompactionRecord
	tools       []metrics.ToolRecord
	events      []metrics.HarnessEvent
	scopes      []metrics.CallScope
}

func record[T any](ctx context.Context, m *MetricsRecorder, list *[]T, r T) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scopes = append(m.scopes, metrics.ScopeFromContext(ctx))
	if list != nil {
		*list = append(*list, r)
	}
}

func recorded[T any](m *MetricsRecorder, list *[]T) []T {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(*list)
}

func (m *MetricsRecorder) RecordCall(ctx context.Context, r metrics.CallRecord) {
	record(ctx, m, &m.calls, r)
}

func (m *MetricsRecorder) RecordRetry(ctx context.Context, r metrics.RetryRecord) {
	record(ctx, m, &m.retries, r)
}

func (m *MetricsRecorder) RecordFailover(ctx context.Context, r metrics.FailoverRecord) {
	record(ctx, m, &m.failover, r)
}

func (m *MetricsRecorder) RecordCompaction(ctx context.Context, r metrics.CompactionRecord) {
	record(ctx, m, &m.compactions, r)
}

func (m *MetricsRecorder) RecordToolCall(ctx context.Context, r metrics.ToolRecord) {
	record(ctx, m, &m.tools, r)
}

func (m *MetricsRecorder) RecordCacheTransition(ctx context.Context, r metrics.CacheTransition) {
	record(ctx, m, nil, r)
}

func (m *MetricsRecorder) RecordEvent(ctx context.Context, r metrics.HarnessEvent) {
	record(ctx, m, &m.events, r)
}

func (m *MetricsRecorder) RecordRunInfo(ctx context.Context, r metrics.RunInfo) {
	record(ctx, m, nil, r)
}

func (m *MetricsRecorder) EventRecords() []metrics.HarnessEvent {
	return recorded(m, &m.events)
}

func (m *MetricsRecorder) CompactionRecords() []metrics.CompactionRecord {
	return recorded(m, &m.compactions)
}

func (m *MetricsRecorder) ToolRecords() []metrics.ToolRecord {
	return recorded(m, &m.tools)
}

func (m *MetricsRecorder) ScopeRecords() []metrics.CallScope {
	return recorded(m, &m.scopes)
}

func (m *MetricsRecorder) CallRecords() []metrics.CallRecord {
	return recorded(m, &m.calls)
}

func (m *MetricsRecorder) RetryRecords() []metrics.RetryRecord {
	return recorded(m, &m.retries)
}

func (m *MetricsRecorder) FailoverRecords() []metrics.FailoverRecord {
	return recorded(m, &m.failover)
}
