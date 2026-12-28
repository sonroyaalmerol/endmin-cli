// Package metrics records low-cardinality token, cost and runtime telemetry for
// model calls in OpenTelemetry GenAI and Prometheus compatible shape, with no
// dependency outside the standard library and internal/spec.
package metrics

import (
	"context"
	"sync/atomic"
	"time"
)

// CallScope names the workflow run and session a call belongs to. It is kept
// out of Sink attributes, where it would be high cardinality, and travels in
// the context and per-run JSONL envelopes instead.
type CallScope struct {
	Worker    uint64 `json:"worker,omitempty"`
	RunID     string `json:"runId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Stage     string `json:"stage,omitempty"`
	Role      string `json:"role,omitempty"`
	Operation string `json:"operation,omitempty"`
}

var nextWorker atomic.Uint64

func WorkerContext(ctx context.Context) context.Context {
	return WithScope(ctx, CallScope{Worker: nextWorker.Add(1)})
}

type scopeKey struct{}

type liveKey struct{}

// WithLiveScope adds a scope read at each record instead of once, for what
// changes under a long call, such as the stage of a workflow run. Fields set
// with WithScope win over it.
func WithLiveScope(ctx context.Context, live func() CallScope) context.Context {
	if ctx == nil {
		ctx = baseContext{}
	}
	if live == nil {
		return ctx
	}
	return context.WithValue(ctx, liveKey{}, live)
}

// WithScope merges the non-empty fields of scope onto the scope already in ctx,
// so an inner caller cannot drop the run or session an outer one set.
func WithScope(ctx context.Context, scope CallScope) context.Context {
	if ctx == nil {
		ctx = baseContext{}
	}
	// Only the fixed scope is merged: folding the live one in would fix it.
	fixed, _ := ctx.Value(scopeKey{}).(CallScope)
	return context.WithValue(ctx, scopeKey{}, fixed.merge(scope))
}

// baseContext is the nil-safe parent WithScope uses, so a nil ctx needs no
// context.Background() call.
type baseContext struct{}

func (baseContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (baseContext) Done() <-chan struct{}       { return nil }
func (baseContext) Err() error                  { return nil }
func (baseContext) Value(any) any               { return nil }

// ScopeFromContext returns the scope in ctx, or the zero scope when there is
// none or ctx is nil.
func ScopeFromContext(ctx context.Context) CallScope {
	if ctx == nil {
		return CallScope{}
	}
	scope, _ := ctx.Value(scopeKey{}).(CallScope)
	if live, ok := ctx.Value(liveKey{}).(func() CallScope); ok {
		return live().merge(scope)
	}
	return scope
}

func (s CallScope) merge(over CallScope) CallScope {
	if over.Worker != 0 {
		s.Worker = over.Worker
	}
	if over.RunID != "" {
		s.RunID = over.RunID
	}
	if over.SessionID != "" {
		s.SessionID = over.SessionID
	}
	if over.Stage != "" {
		s.Stage = over.Stage
	}
	if over.Role != "" {
		s.Role = over.Role
	}
	if over.Operation != "" {
		s.Operation = over.Operation
	}
	return s
}
