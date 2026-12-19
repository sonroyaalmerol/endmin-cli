package core

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func newFlushTestRun(tb testing.TB, dir string) (*Run, *runLog) {
	tb.Helper()
	file, err := os.OpenFile(filepath.Join(dir, eventsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := file.Close(); err != nil {
			tb.Error(err)
		}
	})
	r := &Run{id: "run", core: &Core{opts: options{logger: slog.New(slog.DiscardHandler)}}}
	r.metaDirty.Store(true)
	return r, &runLog{dir: dir, file: file, live: true}
}

func BenchmarkIdleFlush(b *testing.B) {
	r, log := newFlushTestRun(b, b.TempDir())
	if err := r.flush(log, true); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := r.flush(log, true); err != nil {
			b.Fatal(err)
		}
	}
}

func TestSetTitleWritesMetaOnNextFlush(t *testing.T) {
	dir := t.TempDir()
	r, log := newFlushTestRun(t, dir)
	if err := r.flush(log, true); err != nil {
		t.Fatal(err)
	}
	r.SetTitle("parser")
	if err := r.flush(log, true); err != nil {
		t.Fatal(err)
	}
	meta, err := readMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "parser" {
		t.Fatalf("meta title = %q, want parser after SetTitle", meta.Title)
	}
}

func TestSetTitleUnchangedLeavesMetaClean(t *testing.T) {
	dir := t.TempDir()
	r, log := newFlushTestRun(t, dir)
	r.SetTitle("parser")
	if err := r.flush(log, true); err != nil {
		t.Fatal(err)
	}
	r.SetTitle("parser")
	if r.metaDirty.Load() {
		t.Fatal("setting the same title marked metadata dirty")
	}
}

func TestIdleFlushLeavesMetaFileUntouched(t *testing.T) {
	dir := t.TempDir()
	r, log := newFlushTestRun(t, dir)
	if err := r.flush(log, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, metaFile)
	beforeData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var flushErr error
	allocs := testing.AllocsPerRun(50, func() {
		flushErr = r.flush(log, true)
	})
	if flushErr != nil {
		t.Fatal(flushErr)
	}
	afterData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeData, afterData) || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("meta file changed after idle flush: bytes equal %v, modtime %s to %s", bytes.Equal(beforeData, afterData), beforeInfo.ModTime(), afterInfo.ModTime())
	}
	if allocs != 0 {
		t.Fatalf("idle flush allocated %.0f objects, want 0 with nothing changed", allocs)
	}
}

func TestFlushWritesMetaWhenLiveChanges(t *testing.T) {
	dir := t.TempDir()
	r, log := newFlushTestRun(t, dir)
	if err := r.flush(log, true); err != nil {
		t.Fatal(err)
	}
	if err := r.flush(log, false); err != nil {
		t.Fatal(err)
	}
	meta, err := readMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Live {
		t.Fatal("meta live = true, want false after flush with live false")
	}
}

func TestFailedMetaSaveRetriesOnNextFlush(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "run")
	file, err := os.OpenFile(filepath.Join(root, eventsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	r := &Run{id: "run", core: &Core{opts: options{logger: slog.New(slog.DiscardHandler)}}}
	r.SetTitle("parser")
	log := &runLog{dir: dir, file: file, live: true}
	if err := r.flush(log, true); err == nil {
		t.Fatal("flush to a missing run directory succeeded, want a write error")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.flush(log, true); err != nil {
		t.Fatalf("retry flush = %v, want nil", err)
	}
	meta, err := readMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "parser" {
		t.Fatalf("meta title = %q, want parser after retry", meta.Title)
	}
}
