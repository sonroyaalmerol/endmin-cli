package kv_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
)

func open(t *testing.T, path string) *kv.DB {
	t.Helper()
	db, err := kv.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close %s: %v", path, err)
		}
	})
	return db
}

func update(t *testing.T, db *kv.DB, fn func(*kv.Tx) error) {
	t.Helper()
	if err := db.Update(fn); err != nil {
		t.Fatalf("update: %v", err)
	}
}

func put(t *testing.T, db *kv.DB, bucket, key, value string) {
	t.Helper()
	update(t, db, func(tx *kv.Tx) error {
		return tx.Put(bucket, key, []byte(value))
	})
}

func snapshot(t *testing.T, db *kv.DB, bucket string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := db.View(func(tx *kv.Tx) error {
		return tx.Scan(bucket, "", func(key string, value []byte) error {
			out[key] = string(value)
			return nil
		})
	})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	return out
}

func TestTruncationRestoresPriorState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	put(t, db, "b", "a", "one")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	seedSize := info.Size()
	update(t, db, func(tx *kv.Tx) error {
		if err := tx.Put("b", "x", []byte("two")); err != nil {
			return err
		}
		return tx.Put("b", "y", []byte("three"))
	})
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if int64(len(data)) <= seedSize {
		t.Fatalf("second transaction did not grow the file: %d <= %d", len(data), seedSize)
	}
	want := map[string]string{"a": "one"}
	for cut := seedSize; cut < int64(len(data)); cut++ {
		t.Run(strconv.FormatInt(cut, 10), func(t *testing.T) {
			cutPath := filepath.Join(dir, fmt.Sprintf("cut-%d.db", cut))
			if err := os.WriteFile(cutPath, data[:cut], 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			cutDB := open(t, cutPath)
			if got := snapshot(t, cutDB, "b"); !maps.Equal(got, want) {
				t.Fatalf("state = %v, want %v", got, want)
			}
			cutInfo, err := os.Stat(cutPath)
			if err != nil {
				t.Fatalf("stat: %v", err)
			}
			if cutInfo.Size() != seedSize {
				t.Fatalf("size = %d, want %d", cutInfo.Size(), seedSize)
			}
		})
	}
	fullPath := filepath.Join(dir, "full.db")
	if err := os.WriteFile(fullPath, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	fullDB := open(t, fullPath)
	got := snapshot(t, fullDB, "b")
	wantFull := map[string]string{"a": "one", "x": "two", "y": "three"}
	if !maps.Equal(got, wantFull) {
		t.Fatalf("state = %v, want %v", got, wantFull)
	}
}

func TestCorruptTailIsTruncated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	put(t, db, "b", "a", "one")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	seedSize := info.Size()
	put(t, db, "b", "x", "two")
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	data[len(data)-10] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	reopened := open(t, path)
	got := snapshot(t, reopened, "b")
	want := map[string]string{"a": "one"}
	if !maps.Equal(got, want) {
		t.Fatalf("state = %v, want %v", got, want)
	}
	reopenedInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if reopenedInfo.Size() != seedSize {
		t.Fatalf("size = %d, want %d", reopenedInfo.Size(), seedSize)
	}
}

func TestTwoHandlesShareCommits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	first := open(t, path)
	second := open(t, path)
	put(t, first, "b", "one", "1")
	if got := snapshot(t, second, "b"); got["one"] != "1" {
		t.Fatalf("second handle did not see first commit: %v", got)
	}
	put(t, second, "b", "two", "2")
	if got := snapshot(t, first, "b"); got["two"] != "2" {
		t.Fatalf("first handle did not see second commit: %v", got)
	}
	put(t, first, "b", "one", "one")
	if got := snapshot(t, second, "b"); got["one"] != "one" {
		t.Fatalf("second handle did not see overwrite: %v", got)
	}
	if err := second.Compact(); err != nil {
		t.Fatalf("compact: %v", err)
	}
	got := snapshot(t, first, "b")
	want := map[string]string{"one": "one", "two": "2"}
	if !maps.Equal(got, want) {
		t.Fatalf("state after compaction = %v, want %v", got, want)
	}
	put(t, first, "b", "three", "3")
	if got := snapshot(t, second, "b"); got["three"] != "3" {
		t.Fatalf("second handle did not see post-compaction commit: %v", got)
	}
}

func TestConcurrentIncrements(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	put(t, db, "c", "n", "0")
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			err := db.Update(func(tx *kv.Tx) error {
				value, ok := tx.Get("c", "n")
				if !ok {
					return errors.New("counter is missing")
				}
				n, err := strconv.Atoi(string(value))
				if err != nil {
					return err
				}
				return tx.Put("c", "n", []byte(strconv.Itoa(n+1)))
			})
			if err != nil {
				t.Errorf("update: %v", err)
			}
		})
	}
	wg.Wait()
	got := snapshot(t, db, "c")
	if got["n"] != "50" {
		t.Fatalf("counter = %q, want 50", got["n"])
	}
}

func TestConcurrentHandlesReadWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	seed := open(t, path)
	put(t, seed, "c", "n", "0")
	const (
		handles = 4
		writes  = 25
	)
	handlesList := make([]*kv.DB, handles)
	for i := range handlesList {
		handlesList[i] = open(t, path)
	}
	var wg sync.WaitGroup
	for i, db := range handlesList {
		wg.Go(func() {
			for range writes {
				err := db.Update(func(tx *kv.Tx) error {
					value, ok := tx.Get("c", "n")
					if !ok {
						return errors.New("counter is missing")
					}
					n, err := strconv.Atoi(string(value))
					if err != nil {
						return err
					}
					if err := tx.Put("c", "n", []byte(strconv.Itoa(n+1))); err != nil {
						return err
					}
					return tx.Put("b", fmt.Sprintf("handle-%d", i), []byte(strconv.Itoa(n+1)))
				})
				if err != nil {
					t.Errorf("handle %d update: %v", i, err)
					return
				}
			}
		})
	}
	for i, db := range handlesList {
		wg.Go(func() {
			for range writes {
				err := db.View(func(tx *kv.Tx) error {
					value, ok := tx.Get("c", "n")
					if !ok {
						return errors.New("counter is missing")
					}
					if _, err := strconv.Atoi(string(value)); err != nil {
						return fmt.Errorf("counter %q: %w", value, err)
					}
					return tx.Scan("b", "", func(key string, value []byte) error {
						if _, err := strconv.Atoi(string(value)); err != nil {
							return fmt.Errorf("key %s has bad value %q: %w", key, value, err)
						}
						return nil
					})
				})
				if err != nil {
					t.Errorf("handle %d view: %v", i, err)
					return
				}
			}
		})
	}
	wg.Wait()
	want := strconv.Itoa(handles * writes)
	for i, db := range append(handlesList, seed) {
		got := snapshot(t, db, "c")
		if got["n"] != want {
			t.Fatalf("handle %d counter = %q, want %q", i, got["n"], want)
		}
		state := snapshot(t, db, "b")
		if len(state) != handles {
			t.Fatalf("handle %d state = %v", i, state)
		}
	}
	reopened := open(t, path)
	if got := snapshot(t, reopened, "c"); got["n"] != want {
		t.Fatalf("reopened counter = %q, want %q", got["n"], want)
	}
}

func TestOpenReadOnlyReadsWithoutWriting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db, err := kv.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	put(t, db, "b", "k", "v")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	entriesBefore, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	readOnly, err := kv.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	t.Cleanup(func() {
		if err := readOnly.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if got := snapshot(t, readOnly, "b"); got["k"] != "v" {
		t.Fatalf("read-only snapshot = %v, want v", got)
	}
	if err := readOnly.Update(func(*kv.Tx) error { return nil }); !errors.Is(err, kv.ErrReadOnly) {
		t.Fatalf("Update error = %v, want ErrReadOnly", err)
	}
	if err := readOnly.Compact(); !errors.Is(err, kv.ErrReadOnly) {
		t.Fatalf("Compact error = %v, want ErrReadOnly", err)
	}
	if err := readOnly.DropBuckets("b"); !errors.Is(err, kv.ErrReadOnly) {
		t.Fatalf("DropBuckets error = %v, want ErrReadOnly", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("OpenReadOnly changed the database file")
	}
	entriesAfter, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("OpenReadOnly left %d files, want %d", len(entriesAfter), len(entriesBefore))
	}
}

func TestOpenReadOnlyMissingStoreCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "missing.db")
	if _, err := kv.OpenReadOnly(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenReadOnly error = %v, want ErrNotExist", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("OpenReadOnly created %v", entries)
	}
}

func TestViewIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	put(t, db, "b", "k", "v")
	err := db.View(func(tx *kv.Tx) error {
		if err := tx.Put("b", "k", []byte("other")); !errors.Is(err, kv.ErrReadOnly) {
			t.Fatalf("put error = %v, want ErrReadOnly", err)
		}
		if err := tx.Delete("b", "k"); !errors.Is(err, kv.ErrReadOnly) {
			t.Fatalf("delete error = %v, want ErrReadOnly", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	if got := snapshot(t, db, "b"); got["k"] != "v" {
		t.Fatalf("value = %q, want v", got["k"])
	}
}

func TestAutoCompaction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	value := make([]byte, 64<<10)
	update(t, db, func(tx *kv.Tx) error {
		for i := range 80 {
			value[0] = byte(i)
			if err := tx.Put("b", fmt.Sprintf("k%02d", i), value); err != nil {
				return err
			}
		}
		return nil
	})
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if before.Size() <= 4<<20 {
		t.Fatalf("file size = %d, want more than 4 MiB", before.Size())
	}
	update(t, db, func(tx *kv.Tx) error {
		for i := range 80 {
			value[0] = byte(i + 1)
			if err := tx.Put("b", fmt.Sprintf("k%02d", i), value); err != nil {
				return err
			}
		}
		return nil
	})
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if after.Size() > before.Size()+1<<20 {
		t.Fatalf("auto compaction did not run: %d > %d", after.Size(), before.Size())
	}
	err = db.View(func(tx *kv.Tx) error {
		for i := range 80 {
			key := fmt.Sprintf("k%02d", i)
			value, ok := tx.Get("b", key)
			if !ok {
				return fmt.Errorf("missing key %s", key)
			}
			if len(value) != 64<<10 || value[0] != byte(i+1) {
				return fmt.Errorf("key %s has stale value", key)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	reopened := open(t, path)
	err = reopened.View(func(tx *kv.Tx) error {
		value, ok := tx.Get("b", "k79")
		if !ok {
			return errors.New("key k79 is missing")
		}
		if value[0] != 80 {
			return fmt.Errorf("key k79 has value %d, want 80", value[0])
		}
		return nil
	})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
}

func TestConcurrentViewAndUpdate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	put(t, db, "b", "k", "seed")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := db.Update(func(tx *kv.Tx) error {
				return tx.Put("b", "k", []byte("next"))
			}); err != nil {
				t.Errorf("update: %v", err)
				return
			}
		}
	})
	for range 20 {
		wg.Go(func() {
			for range 20 {
				err := db.View(func(tx *kv.Tx) error {
					if _, ok := tx.Get("b", "k"); !ok {
						return errors.New("key is missing")
					}
					return tx.Scan("b", "", func(key string, value []byte) error {
						if key != "k" {
							return fmt.Errorf("unexpected key %q", key)
						}
						return nil
					})
				})
				if err != nil {
					t.Errorf("view: %v", err)
					return
				}
			}
		})
	}
	for range 20 {
		wg.Go(func() {
			for range 20 {
				if got := snapshot(t, db, "b"); len(got) != 1 {
					t.Errorf("snapshot = %v", got)
					return
				}
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestPendingTailReplayAfterCommit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	first := open(t, path)
	put(t, first, "b", "k", "one")
	second := open(t, path)
	garbage := bytes.Repeat([]byte{0xff}, 24)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := file.Write(garbage); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- second.View(func(tx *kv.Tx) error {
			value, ok := tx.Get("b", "k")
			if !ok {
				return errors.New("key is missing")
			}
			if string(value) != "one" {
				return fmt.Errorf("value = %q, want one", value)
			}
			return nil
		})
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("view with garbage tail: %v", err)
		}
	case <-timer.C:
		t.Fatal("view did not return while a garbage tail was present")
	}
	put(t, first, "b", "k", "two")
	got := snapshot(t, second, "b")
	if got["k"] != "two" {
		t.Fatalf("second handle value = %q, want two", got["k"])
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	err = second.View(func(tx *kv.Tx) error {
		return tx.Scan("b", "", func(key string, value []byte) error {
			return nil
		})
	})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	if info.Size() <= 0 {
		t.Fatalf("file size = %d", info.Size())
	}
}

func TestKeySnapshotsIncludePendingChanges(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "keys.db"))
	put(t, db, "a", "item1", "1")
	put(t, db, "a", "item2", "2")
	update(t, db, func(tx *kv.Tx) error {
		if err := tx.Delete("a", "item2"); err != nil {
			return err
		}
		for _, key := range []string{"item3", "item1", "other", "item0"} {
			if err := tx.Put("a", key, []byte("new")); err != nil {
				return err
			}
		}
		if err := tx.Put("b", "item2", nil); err != nil {
			return err
		}
		keys := tx.Keys("a", "item")
		if got := tx.RangeKeys("a", "item1", "other"); !slices.Equal(got, []string{"item1", "item3"}) {
			t.Errorf("range = %q", got)
		}
		if err := tx.Delete("a", "item0"); err != nil {
			return err
		}
		if !slices.Equal(keys, []string{"item0", "item1", "item3"}) {
			t.Errorf("snapshot = %q", keys)
		}
		return nil
	})
}

func TestTheVersionChangesWithWhatIsStored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, other := open(t, path), open(t, path)
	version := func() (at kv.Version) {
		t.Helper()
		if err := db.View(func(tx *kv.Tx) error { at = tx.Version(); return nil }); err != nil {
			t.Fatal(err)
		}
		return at
	}
	put(t, db, "b", "k", "one")
	last := version()
	if version() != last {
		t.Error("the version changed though nothing was stored")
	}
	for name, change := range map[string]func(){
		"a change here":        func() { put(t, db, "b", "k", "two") },
		"a change of another":  func() { put(t, other, "b", "k", "six") },
		"a compaction":         func() { put(t, db, "b", "k", "ten"); _ = db.Compact() },
		"another's compaction": func() { put(t, other, "b", "k", "one"); _ = other.Compact() },
	} {
		change()
		if now := version(); now == last {
			t.Errorf("%s left the version as it was", name)
		} else {
			last = now
		}
	}
}
