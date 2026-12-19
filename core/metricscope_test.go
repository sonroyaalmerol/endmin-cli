package core

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

type scopeRecorder struct {
	metrics.Recorder
	got []metrics.CallScope
}

func (r *scopeRecorder) RecordCall(ctx context.Context, _ metrics.CallRecord) {
	r.got = append(r.got, metrics.ScopeFromContext(ctx))
}

func TestARuntimeRecordsUnderTheHostsRunAndStage(t *testing.T) {
	inner := &scopeRecorder{Recorder: metrics.Nop()}
	live := metrics.CallScope{}
	rec := scopedRecorder{inner: inner, live: func() metrics.CallScope { return live }}
	own := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "core-run", SessionID: "s1"})

	rec.RecordCall(own, metrics.CallRecord{})
	live = metrics.CallScope{RunID: "wf-run", Stage: "plan"}
	rec.RecordCall(own, metrics.CallRecord{})
	rec.RecordCall(metrics.WithScope(own, metrics.CallScope{Stage: "implement"}), metrics.CallRecord{})

	want := []metrics.CallScope{
		{RunID: "core-run", SessionID: "s1"},
		{RunID: "wf-run", SessionID: "s1", Stage: "plan"},
		{RunID: "wf-run", SessionID: "s1", Stage: "implement"},
	}
	for i, scope := range want {
		if inner.got[i] != scope {
			t.Errorf("record %d filed under %+v, want %+v", i, inner.got[i], scope)
		}
	}
}
