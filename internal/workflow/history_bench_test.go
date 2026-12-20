package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
)

func BenchmarkRunInventory(b *testing.B) {
	s, err := Open(b.TempDir(), nil)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	if err := s.db.Update(func(tx *kv.Tx) error {
		payload := encodeValue(make([]byte, 64<<10), 0600, time.Now())
		for i := range 128 {
			for j := range 5 {
				if err := tx.Put(VFSBucket, fmt.Sprintf("runs/run-%06d/%d", i, j), payload); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		ids, err := s.ListRuns()
		if err != nil || len(ids) != 128 {
			b.Fatal(len(ids), err)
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
	if err := s.db.Update(func(tx *kv.Tx) error {
		payload := []byte(`{"kind":"call","data":{"promptTokens":10000,"cacheReadTokens":9000,"completionTokens":50}}`)
		for i := range 20000 {
			if err := tx.Put(historyBucket, historyKey(now.Add(-time.Duration(i)*time.Second), 0), payload); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		rows, err := s.ReadMetricHistory(now.Add(-99 * time.Second))
		if err != nil || len(rows) != 100 {
			b.Fatal(len(rows), err)
		}
	}
}
