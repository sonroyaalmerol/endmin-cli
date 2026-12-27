package stream_test

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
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

func segmentFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "storage", "streams", "segments", "*.zst"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestAStreamReadsInOrderAcrossSegmentRecordsAndItsTail(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir)
	large := noise(3 << 20)
	appendBytes(t, log, subject, []byte("head"))
	if files := segmentFiles(t, dir); len(files) != 0 {
		t.Fatalf("segments = %v, want a small append to wait in the database", files)
	}
	appendBytes(t, log, subject, large)
	size := appendBytes(t, log, subject, []byte("tail"))
	if len(segmentFiles(t, dir)) == 0 {
		t.Fatal("want the large append to have reached a segment")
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

func TestARolledBackAppendLeavesNoSegment(t *testing.T) {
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
	if files := segmentFiles(t, dir); len(files) != 0 {
		t.Fatalf("segments = %v, want none for a transaction that did not commit", files)
	}
}

func TestAnAppendStaysKeptWhenItsCompactionFails(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir)
	segments := filepath.Join(dir, "storage", "streams", "segments")
	if err := os.RemoveAll(segments); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(segments, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	payload := noise(1 << 20)
	appendBytes(t, log, subject, payload)
	if _, err := log.Compact(subject); err == nil {
		t.Fatal("compaction succeeded, want it to fail for the appends to be tested against")
	}
	if got := read(t, log, math.MaxInt64); !bytes.Equal(got, payload) {
		t.Fatalf("read %d bytes, want the %d appended", len(got), len(payload))
	}
}

func TestDeletingAStreamRetiresTheSegmentsNothingElseUses(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir)
	other := stream.ID{Family: "test", Key: "b"}
	appendBytes(t, log, subject, noise(5<<20))
	appendBytes(t, log, other, noise(5<<20))
	before := len(segmentFiles(t, dir))
	if err := log.Delete(subject); err != nil {
		t.Fatal(err)
	}
	if after := len(segmentFiles(t, dir)); after >= before {
		t.Fatalf("segments = %d, want fewer than %d", after, before)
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
