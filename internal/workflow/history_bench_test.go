package workflow

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func BenchmarkRunInventory(b *testing.B) {
	s, err := Open(b.TempDir(), nil)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	var entries []VFSEntry
	for i := range 128 {
		for j := range 5 {
			entries = append(entries, VFSEntry{Path: fmt.Sprintf("runs/run-%06d/%d", i, j), Data: make([]byte, 64<<10), Mode: 0o600})
		}
	}
	if err := s.FS.WriteTree(entries); err != nil {
		b.Fatal(err)
	}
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
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	record := metrics.Envelope{Kind: "call", Data: json.RawMessage(`{"promptTokens":10000,"cacheReadTokens":9000,"completionTokens":50}`)}
	for i := range 20000 {
		record.Timestamp = now.Add(-time.Duration(i) * time.Second)
		if err := s.AppendMetric("", record); err != nil {
			b.Fatal(err)
		}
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
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	record := metrics.Envelope{Timestamp: time.Now(), Kind: "call", Data: json.RawMessage(`{"promptTokens":10000,"cacheReadTokens":9000,"completionTokens":50}`)}
	b.ReportAllocs()
	for b.Loop() {
		if err := s.AppendMetric("run-000001", record); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadState(b *testing.B) {
	s, err := Open(b.TempDir(), nil)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	if err := s.SaveState("run-000001", State{SessionID: "session", Stage: 2, FastTouched: []string{"a.go", "b.go"}}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		state, err := s.ReadState("run-000001")
		if err != nil || state.Stage != 2 {
			b.Fatal(state.Stage, err)
		}
	}
}

func BenchmarkMetricKey(b *testing.B) {
	line := []byte(`{"ts":"2026-12-21T06:08:54.254384465Z","kind":"tool","scope":{"runId":"run-fYtisx","stage":"execute"},"data":{"name":"todo","status":"ok","duration":6076721,"resultBytes":310}}`)
	b.ReportAllocs()
	for b.Loop() {
		if run, at := metricKey(line); run != "run-fYtisx" || at.IsZero() {
			b.Fatal(run, at)
		}
	}
}
