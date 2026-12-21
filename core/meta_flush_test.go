package core

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
)

func newFlushTestRun(tb testing.TB, dir string) (*Run, *runs.RunLog) {
	tb.Helper()
	logger := slog.New(slog.DiscardHandler)
	r := &Run{id: "run", core: &Core{opts: options{logger: logger}}}
	r.history.MarkMetaDirty()
	log, err := runs.OpenLogAt(dir, "run", logger)
	if err != nil {
		tb.Fatal(err)
	}
	log.SetMeta(r.meta)
	tb.Cleanup(func() {
		if err := log.Close(&r.history, true); err != nil {
			tb.Error(err)
		}
	})
	return r, log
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
	meta, err := runs.ReadMeta(dir)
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
	if r.history.MetaDirty() {
		t.Fatal("setting the same title marked metadata dirty")
	}
}

func TestIdleFlushLeavesMetaFileUntouched(t *testing.T) {
	dir := t.TempDir()
	r, log := newFlushTestRun(t, dir)
	if err := r.flush(log, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, runs.MetaFile)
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
	meta, err := runs.ReadMeta(dir)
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
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	log, err := runs.OpenLogAt(dir, "run", logger)
	if err != nil {
		t.Fatal(err)
	}
	r := &Run{id: "run", core: &Core{opts: options{logger: logger}}}
	log.SetMeta(r.meta)
	t.Cleanup(func() {
		if err := log.Close(&r.history, true); err != nil {
			t.Error(err)
		}
	})
	r.SetTitle("parser")
	metaPath := filepath.Join(dir, runs.MetaFile)
	if err := os.MkdirAll(filepath.Join(metaPath, "block"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.flush(log, true); err == nil {
		t.Fatal("flush while the meta target is a directory succeeded, want a write error")
	}
	if err := os.RemoveAll(metaPath); err != nil {
		t.Fatal(err)
	}
	if err := r.flush(log, true); err != nil {
		t.Fatalf("retry flush = %v, want nil", err)
	}
	meta, err := runs.ReadMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "parser" {
		t.Fatalf("meta title = %q, want parser after retry", meta.Title)
	}
}

func TestRunLogTracksPinChangesIndependentlyOfFallback(t *testing.T) {
	dir := t.TempDir()
	r, log := newFlushTestRun(t, dir)
	r.host = newFixture(t, nil).host
	for _, pin := range []string{"manual", ""} {
		if pin == "" {
			if err := r.Unpin(t.Context()); err != nil {
				t.Fatal(err)
			}
		} else if err := r.SetModel(t.Context(), pin); err != nil {
			t.Fatal(err)
		}
		r.host.sess.setModel("temporary-fallback")
		if err := r.flush(log, true); err != nil {
			t.Fatal(err)
		}
		meta, err := runs.ReadMeta(dir)
		if err != nil {
			t.Fatal(err)
		}
		if meta.Pin != pin || meta.Model != "temporary-fallback" {
			t.Fatalf("saved model %q pin %q, want pin %q", meta.Model, meta.Pin, pin)
		}
	}
}
