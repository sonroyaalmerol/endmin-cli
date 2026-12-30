package workflow

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func BenchmarkRunInventory(b *testing.B) {
	s, err := Open(b.TempDir(), nil)
	must.OK(b, err)
	defer s.Close()
	var entries []VFSEntry
	for i := range 128 {
		for j := range 5 {
			entries = append(entries, VFSEntry{Path: fmt.Sprintf("runs/run-%06d/%d", i, j), Data: make([]byte, 64<<10), Mode: 0o600})
		}
	}
	must.OK(b, s.FS.WriteTree(entries))
	b.ReportAllocs()
	for b.Loop() {
		ids, err := s.ListRuns()
		if err != nil || len(ids) != 128 || ids[0] != "run-000000" || ids[127] != "run-000127" {
			b.Fatal(ids, err)
		}
	}
}

func BenchmarkRecentMetrics(b *testing.B) {
	s, err := Open(b.TempDir(), nil)
	must.OK(b, err)
	defer s.Close()
	now := time.Now()
	record := metrics.Envelope{Kind: "call", Data: json.RawMessage(`{"promptTokens":10000,"cacheReadTokens":9000,"completionTokens":50}`)}
	for i := range 20000 {
		record.Timestamp = now.Add(-time.Duration(i) * time.Second)
		must.OK(b, s.AppendMetric("", record))
	}
	b.ReportAllocs()
	for b.Loop() {
		rows, err := s.ReadMetricHistory(now.Add(-99 * time.Second))
		if err != nil || len(rows) != 100 {
			b.Fatal(len(rows), err)
		}
	}
}

func BenchmarkAppendMetric(b *testing.B) {
	s, err := Open(b.TempDir(), nil)
	must.OK(b, err)
	defer s.Close()
	record := metrics.Envelope{Timestamp: time.Now(), Kind: "call", Data: json.RawMessage(`{"promptTokens":10000,"cacheReadTokens":9000,"completionTokens":50}`)}
	b.ReportAllocs()
	for b.Loop() {
		must.OK(b, s.AppendMetric("run-000001", record))
	}
}

func BenchmarkReadState(b *testing.B) {
	s, err := Open(b.TempDir(), nil)
	must.OK(b, err)
	defer s.Close()
	must.OK(b, s.SaveState("run-000001", State{SessionID: "session", Stage: 2, FastTouched: []string{"a.go", "b.go"}}))
	b.ReportAllocs()
	for b.Loop() {
		state, err := s.ReadState("run-000001")
		if err != nil || state.Stage != 2 {
			b.Fatal(state.Stage, err)
		}
	}
}
