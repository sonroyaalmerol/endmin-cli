package metrics_test

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func BenchmarkRecordToolCall(b *testing.B) {
	c := metrics.NewCollector()
	ctx := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-bench", SessionID: "sess-bench", Stage: "execute"})
	record := metrics.ToolRecord{Name: "read_file", Status: metrics.ToolOK, ResultBytes: 512, Input: metrics.InputDigest(`{"path":"a.go"}`)}
	b.ReportAllocs()
	for b.Loop() {
		c.RecordToolCall(ctx, record)
	}
}
