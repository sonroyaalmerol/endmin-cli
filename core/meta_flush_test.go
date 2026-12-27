package core

import (
	"database/sql"
	"errors"
	"log/slog"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

func newFlushTestRun(tb testing.TB, dir string) (*Run, *runs.RunLog) {
	tb.Helper()
	logger := slog.New(slog.DiscardHandler)
	r := &Run{id: "run", core: &Core{opts: options{logger: logger}}}
	r.history.MarkMetaDirty()
	log, err := runs.OpenLog(dir, "run", logger)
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
	meta, err := runs.ReadMeta(dir, "run")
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
	before, err := runs.ReadMeta(dir, "run")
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
	after, err := runs.ReadMeta(dir, "run")
	if err != nil {
		t.Fatal(err)
	}
	if !after.Updated.Equal(before.Updated) {
		t.Fatalf("idle flush restamped the meta from %s to %s, want it untouched", before.Updated, after.Updated)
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
	meta, err := runs.ReadMeta(dir, "run")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Live {
		t.Fatal("meta live = true, want false after flush with live false")
	}
}

func stateExec(t *testing.T, agentDir, statement string) {
	t.Helper()
	db, err := tier1.OpenSQLite(t.Context(), storage.StatePath(agentDir), 0)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), statement)
		return err
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestAFailedSaveKeepsItsEventsAndMetaForTheNextFlush(t *testing.T) {
	dir := t.TempDir()
	r, log := newFlushTestRun(t, dir)
	r.history.StartLog(log)
	r.history.Publish(runs.Event{Type: "note"}, pubsub.New[runs.Event](0), true)
	r.SetTitle("parser")
	stateExec(t, dir, "CREATE TRIGGER refuse BEFORE INSERT ON kv_state BEGIN SELECT RAISE(ABORT, 'refused'); END")
	if err := r.flush(log, true); err == nil {
		t.Fatal("flush while the store refuses the meta succeeded, want a write error")
	}
	stateExec(t, dir, "DROP TRIGGER refuse")
	if err := r.flush(log, true); err != nil {
		t.Fatalf("retry flush = %v, want nil", err)
	}
	meta, err := runs.ReadMeta(dir, "run")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "parser" {
		t.Fatalf("meta title = %q, want parser after retry", meta.Title)
	}
	if got := len(r.history.Replay()); got != 1 {
		t.Fatalf("replayed %d events, want the one the failed flush held", got)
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
		meta, err := runs.ReadMeta(dir, "run")
		if err != nil {
			t.Fatal(err)
		}
		if meta.Pin != pin || meta.Model != "temporary-fallback" {
			t.Fatalf("saved model %q pin %q, want pin %q", meta.Model, meta.Pin, pin)
		}
	}
}
