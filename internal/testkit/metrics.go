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

func (m *MetricsRecorder) recordScope(ctx context.Context) {
	m.scopes = append(m.scopes, metrics.ScopeFromContext(ctx))
}

func (m *MetricsRecorder) RecordCall(ctx context.Context, r metrics.CallRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordScope(ctx)
	m.calls = append(m.calls, r)
}

func (m *MetricsRecorder) RecordRetry(ctx context.Context, r metrics.RetryRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordScope(ctx)
	m.retries = append(m.retries, r)
}

func (m *MetricsRecorder) RecordFailover(ctx context.Context, r metrics.FailoverRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordScope(ctx)
	m.failover = append(m.failover, r)
}

func (m *MetricsRecorder) RecordCompaction(ctx context.Context, r metrics.CompactionRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordScope(ctx)
	m.compactions = append(m.compactions, r)
}

func (m *MetricsRecorder) RecordToolCall(ctx context.Context, r metrics.ToolRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordScope(ctx)
	m.tools = append(m.tools, r)
}

func (m *MetricsRecorder) RecordCacheTransition(ctx context.Context, _ metrics.CacheTransition) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordScope(ctx)
}

func (m *MetricsRecorder) RecordEvent(ctx context.Context, r metrics.HarnessEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordScope(ctx)
	m.events = append(m.events, r)
}

func (m *MetricsRecorder) RecordRunInfo(ctx context.Context, _ metrics.RunInfo) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordScope(ctx)
}

func (m *MetricsRecorder) EventRecords() []metrics.HarnessEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.events)
}

func (m *MetricsRecorder) CompactionRecords() []metrics.CompactionRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.compactions)
}

func (m *MetricsRecorder) ToolRecords() []metrics.ToolRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.tools)
}

func (m *MetricsRecorder) ScopeRecords() []metrics.CallScope {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.scopes)
}

func (m *MetricsRecorder) CallRecords() []metrics.CallRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func (m *MetricsRecorder) RetryRecords() []metrics.RetryRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.retries)
}

func (m *MetricsRecorder) FailoverRecords() []metrics.FailoverRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.failover)
}
