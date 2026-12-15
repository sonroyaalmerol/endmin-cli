package base_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIgnoreClosed(t *testing.T) {
	unrelated := errors.New("unrelated")
	tests := []struct {
		name    string
		in      error
		wantNil bool
	}{
		{name: "nil", in: nil, wantNil: true},
		{name: "os.ErrClosed", in: os.ErrClosed, wantNil: true},
		{name: "wrapped os.ErrClosed", in: fmt.Errorf("close: %w", os.ErrClosed), wantNil: true},
		{name: "net.ErrClosed", in: net.ErrClosed, wantNil: true},
		{name: "wrapped net.ErrClosed", in: fmt.Errorf("close: %w", net.ErrClosed), wantNil: true},
		{name: "io.ErrClosedPipe", in: io.ErrClosedPipe, wantNil: true},
		{name: "wrapped io.ErrClosedPipe", in: fmt.Errorf("close: %w", io.ErrClosedPipe), wantNil: true},
		{name: "os.ErrProcessDone", in: os.ErrProcessDone, wantNil: true},
		{name: "wrapped os.ErrProcessDone", in: fmt.Errorf("signal: %w", os.ErrProcessDone), wantNil: true},
		{name: "unrelated", in: unrelated},
		{name: "wrapped unrelated", in: fmt.Errorf("do: %w", unrelated)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := base.IgnoreClosed(tt.in)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("IgnoreClosed(%v) = %v, want nil", tt.in, got)
				}
				return
			}
			if !errors.Is(got, tt.in) {
				t.Fatalf("IgnoreClosed(%v) = %v, want the same error", tt.in, got)
			}
		})
	}
}

func TestJoin(t *testing.T) {
	prior := errors.New("prior")
	next := errors.New("next")
	tests := []struct {
		name  string
		prior error
		fnErr error
		want  []error
	}{
		{name: "both nil", prior: nil, fnErr: nil},
		{name: "prior only", prior: prior, fnErr: nil, want: []error{prior}},
		{name: "fn only", prior: nil, fnErr: next, want: []error{next}},
		{name: "both", prior: prior, fnErr: next, want: []error{prior, next}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.prior
			base.JoinErr(&err, func() error { return tt.fnErr })
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("Join = %v, want nil", err)
				}
				return
			}
			for _, want := range tt.want {
				if !errors.Is(err, want) {
					t.Fatalf("Join = %v, want it to contain %v", err, want)
				}
			}
		})
	}
}

func TestRecover(t *testing.T) {
	var caught error
	func() {
		defer base.Recover(func(err error) { caught = err })
		panic("boom")
	}()
	if caught == nil {
		t.Fatal("Recover did not report the panic")
	}
	if !strings.Contains(caught.Error(), "boom") {
		t.Fatalf("reported error = %v", caught)
	}
	if !strings.Contains(caught.Error(), "goroutine") {
		t.Fatalf("reported error is missing the stack: %v", caught)
	}
	called := false
	func() {
		defer base.Recover(func(error) { called = true })
	}()
	if called {
		t.Fatal("Recover reported a nil panic")
	}
	func() {
		defer base.Recover(nil)
		panic("no reporter")
	}()
}

func TestRandomHex(t *testing.T) {
	tests := []struct {
		name   string
		nbytes int
	}{
		{name: "run id", nbytes: 8},
		{name: "bridge token", nbytes: 16},
		{name: "single byte", nbytes: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := base.RandomHex(tt.nbytes)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tt.nbytes*2 {
				t.Fatalf("length = %d, want %d", len(got), tt.nbytes*2)
			}
			if _, err := hex.DecodeString(got); err != nil {
				t.Fatalf("not hex: %v", err)
			}
			other, err := base.RandomHex(tt.nbytes)
			if err != nil {
				t.Fatal(err)
			}
			if got == other {
				t.Fatalf("values collide: %q", got)
			}
		})
	}
}

func TestPublishDeliversToAllSubscribers(t *testing.T) {
	bus := base.NewBus[int](4)
	first := bus.Subscribe()
	second := bus.Subscribe()
	bus.Publish(1)
	bus.Publish(2)
	for name, sub := range map[string]*base.Subscription[int]{"first": first, "second": second} {
		for _, want := range []int{1, 2} {
			select {
			case got := <-sub.Events():
				if got != want {
					t.Fatalf("%s: event = %d, want %d", name, got, want)
				}
			default:
				t.Fatalf("%s: event %d not delivered", name, want)
			}
		}
		if sub.Dropped() != 0 {
			t.Fatalf("%s: dropped = %d, want 0", name, sub.Dropped())
		}
	}
}

func TestNewUsesDefaultBuffer(t *testing.T) {
	for _, buffer := range []int{0, -1} {
		bus := base.NewBus[int](buffer)
		sub := bus.Subscribe()
		for i := range base.DefaultBusBuffer {
			bus.Publish(i)
		}
		if got := len(sub.Events()); got != base.DefaultBusBuffer {
			t.Fatalf("buffer %d: buffered = %d, want %d", buffer, got, base.DefaultBusBuffer)
		}
		if sub.Dropped() != 0 {
			t.Fatalf("buffer %d: dropped = %d, want 0", buffer, sub.Dropped())
		}
	}
}

func TestPublishDropsWhenBufferFull(t *testing.T) {
	bus := base.NewBus[int](2)
	sub := bus.Subscribe()
	for i := range 5 {
		bus.Publish(i)
	}
	if got := len(sub.Events()); got != 2 {
		t.Fatalf("buffered = %d, want 2", got)
	}
	if got := sub.Dropped(); got != 3 {
		t.Fatalf("dropped = %d, want 3", got)
	}
	<-sub.Events()
	<-sub.Events()
	bus.Publish(9)
	select {
	case got := <-sub.Events():
		if got != 9 {
			t.Fatalf("event = %d, want 9", got)
		}
	default:
		t.Fatal("event not delivered after draining")
	}
}

func TestCloseClosesSubscribers(t *testing.T) {
	bus := base.NewBus[int](1)
	sub := bus.Subscribe()
	bus.Close()
	if _, ok := <-sub.Events(); ok {
		t.Fatal("subscription not closed")
	}
	late := bus.Subscribe()
	if _, ok := <-late.Events(); ok {
		t.Fatal("subscription created after close is not closed")
	}
	bus.Publish(1)
	bus.Close()
}

func TestUnsubscribeIsIdempotent(t *testing.T) {
	bus := base.NewBus[int](2)
	sub := bus.Subscribe()
	sub.Unsubscribe()
	if _, ok := <-sub.Events(); ok {
		t.Fatal("subscription not closed")
	}
	sub.Unsubscribe()
	other := bus.Subscribe()
	bus.Publish(1)
	if got := len(other.Events()); got != 1 {
		t.Fatalf("remaining subscriber buffered = %d, want 1", got)
	}
}

func open(t *testing.T, path string) *base.DB {
	t.Helper()
	db, err := base.OpenDB(path)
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

func update(t *testing.T, db *base.DB, fn func(*base.Tx) error) {
	t.Helper()
	if err := db.Update(fn); err != nil {
		t.Fatalf("update: %v", err)
	}
}

func put(t *testing.T, db *base.DB, bucket, key, value string) {
	t.Helper()
	update(t, db, func(tx *base.Tx) error {
		return tx.Put(bucket, key, []byte(value))
	})
}

func snapshot(t *testing.T, db *base.DB, bucket string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := db.View(func(tx *base.Tx) error {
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
	update(t, db, func(tx *base.Tx) error {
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
	update(t, db, func(tx *base.Tx) error {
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
	update(t, db, func(tx *base.Tx) error {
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
			err := db.Update(func(tx *base.Tx) error {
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
	update(t, db, func(tx *base.Tx) error {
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
	err := db.View(func(tx *base.Tx) error {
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
	update(t, db, func(tx *base.Tx) error {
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
	err := db.Update(func(tx *base.Tx) error {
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
	handlesList := make([]*base.DB, handles)
	for i := range handlesList {
		handlesList[i] = open(t, path)
	}
	var wg sync.WaitGroup
	for i, db := range handlesList {
		wg.Go(func() {
			for range writes {
				err := db.Update(func(tx *base.Tx) error {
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
				err := db.View(func(tx *base.Tx) error {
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
	err := db.View(func(tx *base.Tx) error {
		if err := tx.Put("b", "k", []byte("other")); !errors.Is(err, base.ErrReadOnly) {
			t.Fatalf("put error = %v, want ErrReadOnly", err)
		}
		if err := tx.Delete("b", "k"); !errors.Is(err, base.ErrReadOnly) {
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
	err := db.View(func(tx *base.Tx) error {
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
	update(t, db, func(tx *base.Tx) error {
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
	update(t, db, func(tx *base.Tx) error {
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
	err = db.View(func(tx *base.Tx) error {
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
	err = reopened.View(func(tx *base.Tx) error {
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
			if err := db.Update(func(tx *base.Tx) error {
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
				err := db.View(func(tx *base.Tx) error {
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
		done <- second.View(func(tx *base.Tx) error {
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
	err = second.View(func(tx *base.Tx) error {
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

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "file.txt")
	data := []byte("hello")
	if err := base.WriteFileAtomic(target, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != string(data) {
		t.Fatalf("content = %q, want %q", got, data)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("mode = %o, want 0o600", info.Mode().Perm())
	}
}

func TestWriteOverwrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := base.WriteFileAtomic(target, []byte("new"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "new" {
		t.Fatalf("content = %q, want %q", got, "new")
	}
}

func TestWriteNoLeftovers(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "file.txt")
	if err := base.WriteFileAtomic(target, []byte("data"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if e.Name() != "file.txt" {
			t.Fatalf("leftover entry: %s", e.Name())
		}
	}
}

func TestWriteMissingDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "missing", "file.txt")
	if err := base.WriteFileAtomic(target, []byte("data"), 0o600); err == nil {
		t.Fatal("expected error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if e.Name() != "missing" {
			t.Fatalf("leftover entry: %s", e.Name())
		}
	}
}

// symlink creates link -> target, skipping the test when the host cannot create
// the link. Windows needs Developer Mode or the SeCreateSymbolicLinkPrivilege,
// so an unprivileged CI runner genuinely cannot exercise the symlink path.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func TestResolveExisting(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	symlink(t, real, link)
	file := filepath.Join(real, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolvedReal, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "existing directory", path: real, want: resolvedReal},
		{name: "missing leaf", path: filepath.Join(real, "missing.txt"), want: filepath.Join(resolvedReal, "missing.txt")},
		{name: "missing nested leaf", path: filepath.Join(real, "a", "b.txt"), want: filepath.Join(resolvedReal, "a", "b.txt")},
		{name: "symlink resolved", path: link, want: resolvedReal},
		{name: "symlink with missing leaf", path: filepath.Join(link, "missing.txt"), want: filepath.Join(resolvedReal, "missing.txt")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := basepkg.ResolveExisting(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("resolved = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveExistingKeepsUnresolvableRoot(t *testing.T) {
	path := string(filepath.Separator) + "endmin-cli-pathguard-missing"
	got, err := basepkg.ResolveExisting(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got == "" {
		t.Fatal("resolved path is empty")
	}
}

func TestResolveLenientWalksUpOnNonNotExistErrors(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(file, "child")
	if _, err := basepkg.ResolveExisting(nested); err == nil {
		t.Fatal("ResolveExisting resolved a path through a regular file")
	}
	resolvedFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := basepkg.ResolveLenient(nested), filepath.Join(resolvedFile, "child"); got != want {
		t.Fatalf("lenient = %q, want %q", got, want)
	}
}

func TestResolveLenientMatchesResolveExisting(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "a", "b.txt")
	resolved, err := basepkg.ResolveExisting(missing)
	if err != nil {
		t.Fatal(err)
	}
	if got := basepkg.ResolveLenient(missing); got != resolved {
		t.Fatalf("lenient = %q, want %q", got, resolved)
	}
	unresolvable := string(filepath.Separator) + "endmin-cli-pathguard-missing"
	if got := basepkg.ResolveLenient(unresolvable); got != unresolvable {
		t.Fatalf("lenient = %q, want %q", got, unresolvable)
	}
}

func TestWithin(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "same", path: root, want: true},
		{name: "child", path: filepath.Join(root, "child"), want: true},
		{name: "nested", path: filepath.Join(root, "a", "b"), want: true},
		{name: "parent", path: filepath.Dir(root), want: false},
		{name: "sibling", path: root + "-sibling", want: false},
		{name: "escape", path: filepath.Join(root, "..", "outside"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := basepkg.Within(root, tt.path); got != tt.want {
				t.Fatalf("within(%q, %q) = %v, want %v", root, tt.path, got, tt.want)
			}
		})
	}
}

func TestWithinRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape")
	symlink(t, outside, link)
	resolved, err := basepkg.ResolveExisting(filepath.Join(link, "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if basepkg.Within(root, resolved) {
		t.Fatalf("resolved %q is within %q", resolved, root)
	}
	resolvedLink, err := basepkg.ResolveExisting(link)
	if err != nil {
		t.Fatal(err)
	}
	if basepkg.Within(root, resolvedLink) {
		t.Fatalf("resolved %q is within %q", resolvedLink, root)
	}
}

func TestCwd(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got, err := basepkg.Cwd("")
	if err != nil {
		t.Fatal(err)
	}
	if got != wd {
		t.Fatalf("cwd = %q, want %q", got, wd)
	}
	got, err = basepkg.Cwd(".")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) || got != wd {
		t.Fatalf("cwd = %q, want %q", got, wd)
	}
}

func TestNormalizeDirs(t *testing.T) {
	root := t.TempDir()
	one := filepath.Join(root, "one")
	two := filepath.Join(root, "two")
	tests := []struct {
		name   string
		groups [][]string
		want   []string
	}{
		{name: "empty", groups: nil, want: []string{}},
		{name: "trims and skips blanks", groups: [][]string{{" " + one + " ", "", "  "}}, want: []string{one}},
		{name: "dedupes across groups", groups: [][]string{{one, two}, {one}}, want: []string{one, two}},
		{name: "keeps order", groups: [][]string{{two}, {one}}, want: []string{two, one}},
		{name: "relative to absolute", groups: [][]string{{"."}}, want: []string{mustAbs(t, ".")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := basepkg.NormalizeDirs(tt.groups...)
			if len(got) != len(tt.want) {
				t.Fatalf("dirs = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("dirs = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

// TestWithinAndNormalizeDirsAreCaseInsensitiveOnWindows pins the Windows-only
// behaviour: NTFS compares path components case-insensitively, so `C:\Work` and
// `c:\work` name the same directory and must not be treated as distinct roots.
func TestWithinAndNormalizeDirsAreCaseInsensitiveOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case-insensitive path comparison is Windows only")
	}
	root := filepath.Join(t.TempDir(), "Root")
	if !basepkg.Within(root, filepath.Join(root, "Child")) {
		t.Fatalf("a child of %q was rejected", root)
	}
	if !basepkg.Within(strings.ToUpper(root), filepath.Join(root, "Child")) {
		t.Fatalf("an upper-cased root was rejected")
	}
	if basepkg.Within(root, filepath.Join(root, "..", "Outside")) {
		t.Fatalf("an escape from %q was accepted", root)
	}
	dirs := basepkg.NormalizeDirs(
		[]string{filepath.Join(root, "One")},
		[]string{strings.ToUpper(filepath.Join(root, "One"))},
	)
	if len(dirs) != 1 {
		t.Fatalf("dirs = %v, want the two spellings deduped", dirs)
	}
}

func mustAbs(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

type check struct {
	path  string
	isDir bool
	want  bool
}

type fixture struct {
	name   string
	files  map[string]string
	checks []check
}

func TestMatcherConformance(t *testing.T) {
	fixtures := []fixture{
		{
			name:  "directory only",
			files: map[string]string{".gitignore": "foo/\n"},
			checks: []check{
				{"foo", true, true},
				{"foo", false, false},
				{"foo/bar", false, true},
				{"foo.txt", false, false},
			},
		},
		{
			name:  "root anchored",
			files: map[string]string{".gitignore": "/foo\n"},
			checks: []check{
				{"foo", false, true},
				{"a/foo", false, false},
			},
		},
		{
			name:  "middle slash anchored",
			files: map[string]string{".gitignore": "doc/frotz\n"},
			checks: []check{
				{"doc/frotz", false, true},
				{"a/doc/frotz", false, false},
			},
		},
		{
			name:  "basename at any depth",
			files: map[string]string{".gitignore": "frotz/\n"},
			checks: []check{
				{"frotz", true, true},
				{"a/frotz", true, true},
				{"a/frotz/x", false, true},
			},
		},
		{
			name:  "leading double star",
			files: map[string]string{".gitignore": "**/foo\n"},
			checks: []check{
				{"foo", false, true},
				{"a/foo", false, true},
				{"foo/x", false, true},
			},
		},
		{
			name:  "trailing double star",
			files: map[string]string{".gitignore": "abc/**\n"},
			checks: []check{
				{"abc", true, false},
				{"abc/x", false, true},
				{"x/abc", false, false},
			},
		},
		{
			name:  "trailing double star re-includes contents",
			files: map[string]string{".gitignore": "abc/**\n!abc/keep\n"},
			checks: []check{
				{"abc", true, false},
				{"abc/keep", false, false},
				{"abc/other", false, true},
			},
		},
		{
			name:  "middle double star",
			files: map[string]string{".gitignore": "a/**/b\n"},
			checks: []check{
				{"a/b", false, true},
				{"a/x/b", false, true},
				{"a/x/y/b", false, true},
				{"b", false, false},
			},
		},
		{
			name:  "negation last match wins",
			files: map[string]string{".gitignore": "*.log\n!important.log\n"},
			checks: []check{
				{"a.log", false, true},
				{"important.log", false, false},
				{"a/important.log", false, false},
			},
		},
		{
			name:  "parent exclusion cannot be undone",
			files: map[string]string{".gitignore": "dir/\n!dir/a\n"},
			checks: []check{
				{"dir", true, true},
				{"dir/a", false, true},
			},
		},
		{
			name:  "directory re-inclusion",
			files: map[string]string{".gitignore": "dir/\n!dir/\n"},
			checks: []check{
				{"dir", true, false},
				{"dir/a", false, false},
			},
		},
		{
			name:  "file re-inclusion",
			files: map[string]string{".gitignore": "dir/*\n!dir/keep\n"},
			checks: []check{
				{"dir/a", false, true},
				{"dir/keep", false, false},
			},
		},
		{
			name:  "escaped comment and negation",
			files: map[string]string{".gitignore": "\\#file\n\\!file\n"},
			checks: []check{
				{"#file", false, true},
				{"!file", false, true},
			},
		},
		{
			name:  "trailing spaces",
			files: map[string]string{".gitignore": "space   \nesc\\ \n"},
			checks: []check{
				{"space", false, true},
				{"esc ", false, true},
			},
		},
		{
			name: "nested overrides",
			files: map[string]string{
				".gitignore":     "*.txt\n",
				"sub/.gitignore": "!keep.txt\n",
			},
			checks: []check{
				{"keep.txt", false, true},
				{"sub/keep.txt", false, false},
				{"sub/other.txt", false, true},
			},
		},
		{
			name: "info exclude is lowest priority",
			files: map[string]string{
				".git/info/exclude": "excluded.txt\n",
				".gitignore":        "!excluded.txt\n",
			},
			checks: []check{
				{"excluded.txt", false, false},
				{"other.txt", false, false},
			},
		},
		{
			name:  "info exclude applies",
			files: map[string]string{".git/info/exclude": "excluded.txt\n"},
			checks: []check{
				{"excluded.txt", false, true},
			},
		},
		{
			name:  "character class negation",
			files: map[string]string{".gitignore": "[!a]*.txt\n"},
			checks: []check{
				{"b.txt", false, true},
				{"a.txt", false, false},
			},
		},
		{
			name:  "malformed pattern",
			files: map[string]string{".gitignore": "[\n"},
			checks: []check{
				{"x", false, false},
			},
		},
		{
			name:  "git directory is always ignored",
			files: map[string]string{},
			checks: []check{
				{".git", true, true},
				{".git/config", false, true},
				{"sub/.git/config", false, true},
			},
		},
	}
	for _, item := range fixtures {
		t.Run(item.name, func(t *testing.T) {
			root := t.TempDir()
			paths := make([]string, 0, len(item.files))
			for path := range item.files {
				paths = append(paths, path)
			}
			sort.Strings(paths)
			for _, path := range paths {
				full := filepath.Join(root, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(item.files[path]), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			matcher := base.NewIgnoreMatcher(root)
			for _, want := range item.checks {
				if got := matcher.Ignored(want.path, want.isDir); got != want.want {
					t.Errorf("Ignored(%q, %v) = %v, want %v", want.path, want.isDir, got, want.want)
				}
			}
		})
	}
}

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern string
		rel     string
		want    bool
	}{
		{"*.go", "a/b.go", true},
		{"*.go", "a/b.txt", false},
		{"**/foo", "a/b/foo", true},
		{"a/**/b", "a/x/y/b", true},
		{"abc/**", "abc/x/y", true},
		{"abc/**", "abc", false},
		{"abc/**", "abc/x", true},
		{"**/abc/**", "abc", false},
		{"**/abc/**", "abc/x", true},
		{"[!a].txt", "b.txt", true},
		{"[!a].txt", "a.txt", false},
		{"[", "x", false},
	}
	for _, item := range cases {
		if got := base.MatchIgnore(item.pattern, item.rel); got != item.want {
			t.Errorf("Match(%q, %q) = %v, want %v", item.pattern, item.rel, got, item.want)
		}
	}
}

func TestMatcherReadsGitignoreLazily(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", ".gitignore"), []byte("*.tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	matcher := base.NewIgnoreMatcher(root)
	if matcher.Ignored("a/x.tmp", false) != true {
		t.Fatal("expected the nested rule to apply")
	}
	if err := os.WriteFile(filepath.Join(root, "a", ".gitignore"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if !matcher.Ignored("a/x.tmp", false) {
		t.Fatal("expected the cached rule set to persist")
	}
	if strings.Contains(filepath.ToSlash(root), "\\") {
		t.Fatal("unexpected separator")
	}
}

func TestMatcherCachesRepeatedLookups(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".gitignore":     "*.log\n",
		"a/.gitignore":   "!keep.log\nbuild/\n",
		"a/b/c/deep.txt": "",
		"a/b/c/deep.log": "",
		"a/b/c/keep.log": "",
	}
	for path, content := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	matcher := base.NewIgnoreMatcher(root)
	checks := []check{
		{"a", true, false},
		{"a/keep.log", false, false},
		{"a/other.log", false, true},
		{"a/build", true, true},
		{"a/build/x", false, true},
		{"a/b/c", true, false},
		{"a/b/c/deep.txt", false, false},
		{"a/b/c/deep.log", false, true},
		{"a/b/c/keep.log", false, false},
	}
	for round := range 3 {
		for _, want := range checks {
			if got := matcher.Ignored(want.path, want.isDir); got != want.want {
				t.Fatalf("round %d Ignored(%q, %v) = %v, want %v", round, want.path, want.isDir, got, want.want)
			}
		}
	}
}

func newDir(t *testing.T) *basepkg.ScratchDir {
	t.Helper()
	dir, err := basepkg.NewScratchDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
	return dir
}

// TestNewCreatesPrivateDirectory checks the 0o700 scratch directory. POSIX
// permissions are advisory on Windows, where os.Stat reports a synthesised mode
// and Chmod cannot deny the owner, so the assertion only runs on Unix.
func TestNewCreatesPrivateDirectory(t *testing.T) {
	dir := newDir(t)
	info, err := os.Stat(dir.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatal("scratch path is not a directory")
	}
	if runtime.GOOS == "windows" {
		return
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("mode = %o, want 700", mode)
	}
}

// TestMap maps paths under the system temp directory into the scratch dir. The
// temp root is read from os.TempDir instead of a hardcoded /tmp so the same
// expectation holds on Windows, where the root is %TEMP%.
func TestMap(t *testing.T) {
	dir := newDir(t)
	temp := filepath.Clean(os.TempDir())
	outside := filepath.Join(filepath.VolumeName(temp)+string(filepath.Separator), "endmin-scratch-outside", "file.txt")
	tests := []struct {
		name string
		path string
		want string
		ok   bool
	}{
		{name: "tmp file", path: filepath.Join(temp, "endmin-scratch", "a.txt"), want: filepath.Join(dir.Path(), "endmin-scratch", "a.txt"), ok: true},
		{name: "tmp root", path: temp, want: dir.Path(), ok: true},
		{name: "nested tmp", path: filepath.Join(temp, "a", "b", "c"), want: filepath.Join(dir.Path(), "a", "b", "c"), ok: true},
		{name: "cleaned tmp", path: temp + string(filepath.Separator) + "a" + string(filepath.Separator) + ".." + string(filepath.Separator) + "b", want: filepath.Join(dir.Path(), "b"), ok: true},
		{name: "non tmp", path: outside, want: "", ok: false},
		{name: "escape", path: temp + string(filepath.Separator) + ".." + string(filepath.Separator) + "endmin-scratch-outside" + string(filepath.Separator) + "file.txt", want: "", ok: false},
		{name: "already inside", path: filepath.Join(dir.Path(), "nested", "a.txt"), want: filepath.Join(dir.Path(), "nested", "a.txt"), ok: true},
		{name: "already inside root", path: dir.Path(), want: dir.Path(), ok: true},
		{name: "empty", path: "", want: "", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := dir.Map(tt.path)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("Map(%q) = %q, %v, want %q, %v", tt.path, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestCloseRemovesNestedFilesWithReadOnlyDirs proves Close can recover from a
// read-only directory. Windows ACLs do not derive from the mode bits Chmod sets,
// so making a directory read-only there is a no-op and the recovery path cannot
// be exercised; the assertion is Unix only.
func TestCloseRemovesNestedFilesWithReadOnlyDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("read-only directories need POSIX permission bits")
	}
	parent := t.TempDir()
	dir, err := basepkg.NewScratchDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(dir.Path(), "readonly", "deep")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "file.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir.Path(), "readonly"), 0o500); err != nil {
		t.Fatal(err)
	}
	path := dir.Path()
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratch dir still exists: %v", err)
	}
	if err := dir.Close(); err != nil {
		t.Fatalf("second close = %v", err)
	}
}

func TestSweepRemovesDeadProcessDirs(t *testing.T) {
	parent := t.TempDir()
	pid := deadPID(t)
	dead := filepath.Join(parent, fmt.Sprintf("%d-stale", pid))
	live := filepath.Join(parent, fmt.Sprintf("%d-live", os.Getpid()))
	unrelated := filepath.Join(parent, "notapid-dir")
	for _, path := range []string{dead, live, unrelated} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dead, ".owner.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadFile := filepath.Join(parent, fmt.Sprintf("%d-file", pid))
	if err := os.WriteFile(deadFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := basepkg.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dead process dir still exists: %v", err)
	}
	for _, path := range []string{live, unrelated, deadFile} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed: %v", path, err)
		}
	}
}

func TestSweepKeepsFreshLocklessDir(t *testing.T) {
	parent := t.TempDir()
	pid := deadPID(t)
	fresh := filepath.Join(parent, fmt.Sprintf("%d-fresh", pid))
	stale := filepath.Join(parent, fmt.Sprintf("%d-stale", pid))
	for _, path := range []string{fresh, stale} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := basepkg.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh lockless dir was removed: %v", err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale lockless dir still exists: %v", err)
	}
}

func TestSweepRemovesUnlockedLockFileWithLivePID(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, fmt.Sprintf("%d-reused", os.Getpid()))
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, ".owner.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := basepkg.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unlocked dir with a live pid prefix still exists: %v", err)
	}
}

func TestSweepRemovesStalePendingDirs(t *testing.T) {
	parent := t.TempDir()
	pid := deadPID(t)
	stale := filepath.Join(parent, fmt.Sprintf(".pending-%d-stale", pid))
	fresh := filepath.Join(parent, fmt.Sprintf(".pending-%d-fresh", pid))
	for _, path := range []string{stale, fresh} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := basepkg.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh pending dir was removed: %v", err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale pending dir still exists: %v", err)
	}
}

func TestNewLeavesNoPendingDir(t *testing.T) {
	parent := t.TempDir()
	dir, err := basepkg.NewScratchDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
	wantPrefix := fmt.Sprintf("%d-", os.Getpid())
	if base := filepath.Base(dir.Path()); !strings.HasPrefix(base, wantPrefix) {
		t.Fatalf("base name %q does not start with %q", base, wantPrefix)
	}
	if _, err := os.Stat(filepath.Join(dir.Path(), ".owner.lock")); err != nil {
		t.Fatalf("owner lock is missing: %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".pending-") {
			t.Fatalf("staging dir was left behind: %q", entry.Name())
		}
	}
}

// deadPID returns the pid of a process that has already exited. The helper is
// the Go toolchain itself rather than `true`, because Windows has no `true`
// binary on PATH; asking the test binary to re-run a no-op instead keeps the
// helper portable without depending on an external shell.
func deadPID(t *testing.T) int {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^$")
	command.Env = append(os.Environ(), "ENDMIN_TEST_DEAD_PID=1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	pid := command.Process.Pid
	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestSweepKeepsLiveDir(t *testing.T) {
	parent := t.TempDir()
	dir, err := basepkg.NewScratchDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := basepkg.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir.Path()); err != nil {
		t.Fatalf("the live dir was removed: %v", err)
	}
}
