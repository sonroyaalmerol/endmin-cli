package workflowdb_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

func open(t *testing.T, path string) *workflowdb.DB {
	t.Helper()
	db, err := workflowdb.Open(path)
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

func update(t *testing.T, db *workflowdb.DB, fn func(*workflowdb.Tx) error) {
	t.Helper()
	if err := db.Update(fn); err != nil {
		t.Fatalf("update: %v", err)
	}
}

func put(t *testing.T, db *workflowdb.DB, bucket, key, value string) {
	t.Helper()
	update(t, db, func(tx *workflowdb.Tx) error {
		return tx.Put(bucket, key, []byte(value))
	})
}

func snapshot(t *testing.T, db *workflowdb.DB, bucket string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := db.View(func(tx *workflowdb.Tx) error {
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
	update(t, db, func(tx *workflowdb.Tx) error {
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

func TestCompactPreservesLiveKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	update(t, db, func(tx *workflowdb.Tx) error {
		for i := range 20 {
			if err := tx.Put("b", fmt.Sprintf("k%02d", i), []byte("old")); err != nil {
				return err
			}
			if err := tx.Put("c", fmt.Sprintf("k%02d", i), []byte("old")); err != nil {
				return err
			}
		}
		return nil
	})
	update(t, db, func(tx *workflowdb.Tx) error {
		for i := range 20 {
			if err := tx.Put("b", fmt.Sprintf("k%02d", i), []byte("new")); err != nil {
				return err
			}
		}
		for i := range 5 {
			if err := tx.Delete("c", fmt.Sprintf("k%02d", i)); err != nil {
				return err
			}
		}
		return nil
	})
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if err := db.Compact(); err != nil {
		t.Fatalf("compact: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if after.Size() >= before.Size() {
		t.Fatalf("compaction did not shrink the file: %d >= %d", after.Size(), before.Size())
	}
	b := snapshot(t, db, "b")
	for i := range 20 {
		key := fmt.Sprintf("k%02d", i)
		if b[key] != "new" {
			t.Fatalf("b/%s = %q, want new", key, b[key])
		}
	}
	c := snapshot(t, db, "c")
	if len(c) != 15 {
		t.Fatalf("c has %d keys, want 15", len(c))
	}
	for i := range 5 {
		key := fmt.Sprintf("k%02d", i)
		if _, ok := c[key]; ok {
			t.Fatalf("deleted key c/%s survived compaction", key)
		}
	}
	reopened := open(t, path)
	if got := snapshot(t, reopened, "b"); !maps.Equal(got, b) {
		t.Fatalf("reopened b = %v, want %v", got, b)
	}
	if got := snapshot(t, reopened, "c"); !maps.Equal(got, c) {
		t.Fatalf("reopened c = %v, want %v", got, c)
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
			err := db.Update(func(tx *workflowdb.Tx) error {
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

func TestScanPrefixOrder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	update(t, db, func(tx *workflowdb.Tx) error {
		for _, key := range []string{"a/3", "a/1", "a/2", "ab/1", "b/1"} {
			if err := tx.Put("b", key, []byte(key)); err != nil {
				return err
			}
		}
		if err := tx.Delete("b", "a/2"); err != nil {
			return err
		}
		return tx.Put("b", "a/0", []byte("a/0"))
	})
	var keys []string
	err := db.View(func(tx *workflowdb.Tx) error {
		return tx.Scan("b", "a/", func(key string, value []byte) error {
			if string(value) != key {
				t.Errorf("value for %s = %q", key, value)
			}
			keys = append(keys, key)
			return nil
		})
	})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	want := []string{"a/0", "a/1", "a/3"}
	if len(keys) != len(want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys = %v, want %v", keys, want)
		}
	}
	update(t, db, func(tx *workflowdb.Tx) error {
		if err := tx.Put("b", "a/4", []byte("a/4")); err != nil {
			return err
		}
		var seen []string
		if err := tx.Scan("b", "a/", func(key string, value []byte) error {
			seen = append(seen, key)
			return nil
		}); err != nil {
			return err
		}
		if len(seen) != 4 || seen[3] != "a/4" {
			return fmt.Errorf("pending scan = %v", seen)
		}
		return nil
	})
}

func TestUpdateRollback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	put(t, db, "b", "keep", "1")
	boom := errors.New("boom")
	err := db.Update(func(tx *workflowdb.Tx) error {
		if err := tx.Put("b", "gone", []byte("2")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("update error = %v, want boom", err)
	}
	got := snapshot(t, db, "b")
	want := map[string]string{"keep": "1"}
	if !maps.Equal(got, want) {
		t.Fatalf("state = %v, want %v", got, want)
	}
	reopened := open(t, path)
	if got := snapshot(t, reopened, "b"); !maps.Equal(got, want) {
		t.Fatalf("reopened state = %v, want %v", got, want)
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
	handlesList := make([]*workflowdb.DB, handles)
	for i := range handlesList {
		handlesList[i] = open(t, path)
	}
	var wg sync.WaitGroup
	for i, db := range handlesList {
		wg.Go(func() {
			for range writes {
				err := db.Update(func(tx *workflowdb.Tx) error {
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
				err := db.View(func(tx *workflowdb.Tx) error {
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

func TestViewIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	put(t, db, "b", "k", "v")
	err := db.View(func(tx *workflowdb.Tx) error {
		if err := tx.Put("b", "k", []byte("other")); !errors.Is(err, workflowdb.ErrReadOnly) {
			t.Fatalf("put error = %v, want ErrReadOnly", err)
		}
		if err := tx.Delete("b", "k"); !errors.Is(err, workflowdb.ErrReadOnly) {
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

func TestGetReturnsCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	put(t, db, "b", "k", "value")
	err := db.View(func(tx *workflowdb.Tx) error {
		value, ok := tx.Get("b", "k")
		if !ok {
			t.Fatal("key is missing")
		}
		value[0] = 'X'
		return nil
	})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	if got := snapshot(t, db, "b"); got["k"] != "value" {
		t.Fatalf("value = %q, want value", got["k"])
	}
}

func TestAutoCompaction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path)
	value := make([]byte, 64<<10)
	update(t, db, func(tx *workflowdb.Tx) error {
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
	update(t, db, func(tx *workflowdb.Tx) error {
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
	err = db.View(func(tx *workflowdb.Tx) error {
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
	err = reopened.View(func(tx *workflowdb.Tx) error {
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
			if err := db.Update(func(tx *workflowdb.Tx) error {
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
				err := db.View(func(tx *workflowdb.Tx) error {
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
		done <- second.View(func(tx *workflowdb.Tx) error {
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
	err = second.View(func(tx *workflowdb.Tx) error {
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

func TestUpdateAfterGarbageTailRewritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	first := open(t, path)
	put(t, first, "b", "seed", "seed")
	second := open(t, path)
	scratchPath := filepath.Join(dir, "scratch.db")
	scratch := open(t, scratchPath)
	put(t, scratch, "b", "b", "payload")
	data, err := os.ReadFile(scratchPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	garbage := bytes.Repeat([]byte{0xff}, len(data))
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
	if got := snapshot(t, second, "b"); !maps.Equal(got, map[string]string{"seed": "seed"}) {
		t.Fatalf("state with garbage tail = %v", got)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	put(t, first, "b", "b", "payload")
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if after.Size() != before.Size() {
		t.Fatalf("size = %d, want %d", after.Size(), before.Size())
	}
	put(t, second, "b", "other", "value")
	got := snapshot(t, open(t, path), "b")
	want := map[string]string{"seed": "seed", "b": "payload", "other": "value"}
	if !maps.Equal(got, want) {
		t.Fatalf("state = %v, want %v", got, want)
	}
}

func TestPendingRecordDiscardedOnRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	first := open(t, path)
	put(t, first, "b", "k", "one")
	second := open(t, path)
	scratchPath := filepath.Join(dir, "scratch.db")
	scratch := open(t, scratchPath)
	put(t, scratch, "b", "j", "two")
	data, err := os.ReadFile(scratchPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	putLen := int(binary.BigEndian.Uint32(data[:4])) + 4
	pending := data[:putLen]
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := file.Write(pending); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := snapshot(t, first, "b"); !maps.Equal(got, map[string]string{"k": "one"}) {
		t.Fatalf("state with pending tail = %v", got)
	}
	put(t, second, "b", "k", "two")
	got := snapshot(t, first, "b")
	want := map[string]string{"k": "two"}
	if !maps.Equal(got, want) {
		t.Fatalf("state after rewrite = %v, want %v", got, want)
	}
}
