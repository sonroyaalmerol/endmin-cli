package workflow

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestMetricsLeaveTheStoreOnceEach(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	record := func(i int, run string) []byte {
		data, err := json.Marshal(metrics.Envelope{Timestamp: at.Add(time.Duration(i) * time.Second), Kind: "call", Scope: metrics.CallScope{RunID: run}, Data: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	fill := func() {
		t.Helper()
		store, err := Open(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WriteFile(filepath.Join(store.RunDir("run-kept01"), "state.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := store.db.Update(func(tx *kv.Tx) error {
			for i, run := range []string{"run-kept01", "run-kept01", "run-gone01", ""} {
				if run == "run-kept01" {
					if err := tx.Put(metricsBucket, fmt.Sprintf("%s/%d", run, i), record(i, run)); err != nil {
						return err
					}
				}
				if err := tx.Put(historyBucket, fmt.Sprintf("%016x", i), record(i, run)); err != nil {
					return err
				}
			}
			return tx.Put(historyBucket, historyFilled, []byte("1"))
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// An older version may go on beside this one and leave more to move.
	for round := 1; round <= 2; round++ {
		fill()
		store, err := Open(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		all, err := store.ReadMetricHistory(time.Time{})
		if err != nil || len(all) != 4*round {
			t.Fatalf("round %d: history has %d records, %v", round, len(all), err)
		}
		kept, err := store.ReadMetrics("run-kept01")
		if err != nil || len(kept) != 2*round {
			t.Fatalf("round %d: the run has %d records, %v", round, len(kept), err)
		}
		if gone, err := store.ReadMetrics("run-gone01"); err != nil || len(gone) != 0 {
			t.Fatalf("a removed run has %d records, %v", len(gone), err)
		}
		if err := store.db.View(func(tx *kv.Tx) error {
			if tx.Has(metricsBucket) || tx.Has(historyBucket) {
				t.Error("the store still has metrics")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
