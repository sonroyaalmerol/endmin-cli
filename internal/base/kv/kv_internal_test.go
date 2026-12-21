package kv

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db
}

func putAll(t *testing.T, db *DB, values map[string]string) {
	t.Helper()
	err := db.Update(func(tx *Tx) error {
		for key, value := range values {
			if err := tx.Put("b", key, []byte(value)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
}

func readAll(t *testing.T, db *DB) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := db.View(func(tx *Tx) error {
		return tx.Scan("b", "", func(key string, value []byte) error {
			out[key] = string(value)
			return nil
		})
	}); err != nil {
		t.Fatalf("view: %v", err)
	}
	return out
}

// TestSnapshotReadsInOffsetOrder overwrites keys out of order so the live
// offsets are scattered, then compacts and checks that the source file is read
// once in ascending offset order and that the data round-trips.
func TestSnapshotReadsInOffsetOrder(t *testing.T) {
	db := openTestDB(t)
	putAll(t, db, map[string]string{"alpha": "a1", "beta": "b1", "gamma": "g1"})
	// Overwrite in reverse so the newest values own the highest offsets while
	// the keys themselves stay sorted the other way.
	putAll(t, db, map[string]string{"gamma": "g2"})
	putAll(t, db, map[string]string{"beta": "b2"})
	putAll(t, db, map[string]string{"alpha": "a2"})

	live := make(map[string]int64, len(db.index["b"]))
	for key, e := range db.index["b"] {
		live[key] = e.off
	}
	// Later writes own the higher offsets, so the last overwrite (alpha) sits
	// furthest from the start.
	if live["gamma"] > live["beta"] || live["beta"] > live["alpha"] {
		t.Fatalf("fixture offsets are not in the intended order: %v", live)
	}

	tmp, err := os.OpenFile(filepath.Join(t.TempDir(), "snapshot.db"), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	defer func() {
		if err := tmp.Close(); err != nil {
			t.Errorf("close snapshot: %v", err)
		}
	}()
	var offsets []int64
	size, index, err := db.snapshotFrom(tmp, func(buf []byte, off int64) (int, error) {
		offsets = append(offsets, off)
		return db.file.ReadAt(buf, off)
	})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(offsets) != len(live) {
		t.Fatalf("reads = %v, want %d reads", offsets, len(live))
	}
	for i := 1; i < len(offsets); i++ {
		if offsets[i] <= offsets[i-1] {
			t.Fatalf("reads are not ascending: %v", offsets)
		}
	}
	if size <= 0 || len(index["b"]) != len(live) {
		t.Fatalf("size = %d, index = %v", size, index)
	}

	if err := db.Compact(); err != nil {
		t.Fatalf("compact: %v", err)
	}
	want := map[string]string{"alpha": "a2", "beta": "b2", "gamma": "g2"}
	if got := readAll(t, db); !maps.Equal(got, want) {
		t.Fatalf("state after compaction = %v, want %v", got, want)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := Open(db.path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened: %v", err)
		}
	}()
	if got := readAll(t, reopened); !maps.Equal(got, want) {
		t.Fatalf("reopened state = %v, want %v", got, want)
	}
}

// TestSnapshotTieBreaksByBucketThenKey keeps the compacted file layout stable
// when several live records somehow share an offset.
func TestSnapshotTieBreaksByBucketThenKey(t *testing.T) {
	db := openTestDB(t)
	db.index = map[string]map[string]entry{
		"z": {"b": {off: 0, length: 1}, "a": {off: 0, length: 1}},
		"a": {"b": {off: 0, length: 1}, "a": {off: 0, length: 1}},
	}
	db.live = 0
	err := db.Update(func(tx *Tx) error {
		for _, bucket := range []string{"a", "z"} {
			for _, key := range []string{"a", "b"} {
				if err := tx.Put(bucket, key, []byte("v")); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	tmp, err := os.OpenFile(filepath.Join(t.TempDir(), "snapshot.db"), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	defer func() {
		if err := tmp.Close(); err != nil {
			t.Errorf("close snapshot: %v", err)
		}
	}()
	_, index, err := db.snapshotFrom(tmp, func(buf []byte, _ int64) (int, error) {
		for i := range buf {
			buf[i] = 'v'
		}
		return len(buf), nil
	})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	// Bucket a sorts first, so its records hold the lowest offsets.
	for bucket, next := range map[string]string{"a": "z"} {
		for key := range index[bucket] {
			if index[bucket][key].off >= index[next][key].off {
				t.Fatalf("%s/%s offset %d does not precede %s/%s offset %d", bucket, key, index[bucket][key].off, next, key, index[next][key].off)
			}
		}
	}
	if got, want := index["a"]["a"].off, int64(recordPrefix("a", "a")); got != want {
		t.Fatalf("first record offset = %d, want %d", got, want)
	}
}

func TestDamageAnywhereKeepsWhatWasCommittedBeforeIt(t *testing.T) {
	db := openTestDB(t)
	putAll(t, db, map[string]string{"kept": "one"})
	kept := db.committed
	putAll(t, db, map[string]string{"kept": "two", "long": strings.Repeat("v", 3*copyBuffer)})
	whole, err := os.ReadFile(db.path)
	if err != nil {
		t.Fatal(err)
	}
	last := int64(len(whole)) - 1
	for _, at := range []int64{kept, kept + lenSize, kept + headerSize, kept + headerSize + 1, kept + headerSize + 4, kept + 40, kept + copyBuffer, last - 10, last} {
		damaged := append([]byte(nil), whole...)
		damaged[at] ^= 0xff
		path := filepath.Join(t.TempDir(), "store.db")
		if err := os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(path)
		if err != nil {
			t.Fatalf("damage at %d: %v", at, err)
		}
		if got := readAll(t, reopened); !maps.Equal(got, map[string]string{"kept": "one"}) {
			t.Errorf("damage at %d leaves %d keys", at, len(got))
		}
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}
}

func benchDB(b *testing.B) *DB {
	b.Helper()
	db, err := Open(filepath.Join(b.TempDir(), "store.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Error(err)
		}
	})
	value := make([]byte, 32<<10)
	if err := db.Update(func(tx *Tx) error {
		for i := range 512 {
			if err := tx.Put("b", fmt.Sprintf("runs/%04d", i), value); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	return db
}

func BenchmarkOpen(b *testing.B) {
	path := benchDB(b).path
	for b.Loop() {
		db, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}
		if err := db.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompact(b *testing.B) {
	db := benchDB(b)
	for b.Loop() {
		if err := db.Compact(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGet(b *testing.B) {
	db := benchDB(b)
	for b.Loop() {
		if err := db.View(func(tx *Tx) error { tx.Get("b", "runs/0007"); return nil }); err != nil {
			b.Fatal(err)
		}
	}
}
