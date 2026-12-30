package stream_test

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"math"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

var subject = stream.ID{Family: "test", Key: "a"}

func open(t *testing.T, dir string) *stream.Log {
	t.Helper()
	log, err := stream.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Error(err)
		}
	})
	return log
}

func noise(n int) []byte {
	out := make([]byte, n)
	source := rand.NewChaCha8([32]byte{1})
	if _, err := source.Read(out); err != nil {
		panic(err)
	}
	return out
}

func appendBytes(t *testing.T, log *stream.Log, id stream.ID, payload []byte) int64 {
	t.Helper()
	var size int64
	if err := log.Update(func(w stream.Writer) (err error) {
		size, err = w.Append(id, payload, time.Unix(1, 0))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return size
}

func read(t *testing.T, log *stream.Log, size int64) []byte {
	t.Helper()
	content, err := log.Reader(subject, size)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(content)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func exec(t *testing.T, dir, query string) (count int) {
	t.Helper()
	db, err := tier1.OpenSQLite(t.Context(), storage.StatePath(dir), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(db.Update(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), query).Scan(&count)
	}), db.Close()); err != nil {
		t.Fatal(err)
	}
	return count
}

func chunkCount(t *testing.T, dir string) int {
	t.Helper()
	return exec(t, dir, `SELECT COUNT(*) FROM stream_index`)
}

func TestAStreamReadsInOrderAcrossChunksAndItsTail(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir)
	large := noise(3 << 20)
	appendBytes(t, log, subject, []byte("head"))
	if chunks := chunkCount(t, dir); chunks != 0 {
		t.Fatalf("%d chunks, want a small append to wait for more", chunks)
	}
	appendBytes(t, log, subject, large)
	size := appendBytes(t, log, subject, []byte("tail"))
	if chunkCount(t, dir) == 0 {
		t.Fatal("want the large append to have been packed")
	}
	want := append(append([]byte("head"), large...), "tail"...)
	if size != int64(len(want)) {
		t.Fatalf("size = %d, want %d", size, len(want))
	}
	if got := read(t, log, math.MaxInt64); !bytes.Equal(got, want) {
		t.Fatalf("read %d bytes that differ from the %d appended", len(got), len(want))
	}
}

func TestAReadUpToASizeStaysTheSameAfterCompaction(t *testing.T) {
	log := open(t, t.TempDir())
	size := appendBytes(t, log, subject, []byte("one,"))
	appendBytes(t, log, subject, []byte("two"))
	if compacted, err := log.Compact(subject); err != nil || !compacted {
		t.Fatalf("compacted = %v, %v; want the tail compacted", compacted, err)
	}
	if got := string(read(t, log, size)); got != "one," {
		t.Fatalf("read = %q, want the bytes up to the earlier size", got)
	}
}

func TestARolledBackAppendLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir)
	abort := errors.New("abort")
	err := log.Update(func(w stream.Writer) error {
		if _, err := w.Append(subject, noise(1<<20), time.Unix(1, 0)); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("update = %v, want the abort", err)
	}
	if chunks := chunkCount(t, dir); chunks != 0 {
		t.Fatalf("%d chunks, want none for a transaction that did not commit", chunks)
	}
}

func TestDeletingAStreamDropsItsChunksAlone(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir)
	other := stream.ID{Family: "test", Key: "b"}
	appendBytes(t, log, subject, noise(5<<20))
	appendBytes(t, log, other, noise(5<<20))
	before := chunkCount(t, dir)
	if err := log.Delete(subject); err != nil {
		t.Fatal(err)
	}
	if after := chunkCount(t, dir); after != before/2 {
		t.Fatalf("%d chunks, want half of %d", after, before)
	}
	if size, err := log.Size(other); err != nil || size != 5<<20 {
		t.Fatalf("other size = %d, %v; want it kept", size, err)
	}
	if _, err := log.Meta(subject); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("meta = %v, want not exist", err)
	}
}

func TestAReadOnlyOpenOfAMissingStoreReportsItAndCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	if _, err := stream.OpenReadOnly(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("open = %v, want not exist", err)
	}
	if entries, err := filepath.Glob(filepath.Join(dir, "*")); err != nil || len(entries) != 0 {
		t.Fatalf("entries = %v, %v; want none", entries, err)
	}
}
