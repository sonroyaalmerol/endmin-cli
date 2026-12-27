package artifact

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

var errRolledBack = errors.New("rolled back to run the transaction again")

type retrying struct {
	*tier1.DB
	between func()
}

func (r retrying) Update(ctx context.Context, fn func(*sql.Tx) error) error {
	err := r.DB.Update(ctx, func(tx *sql.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		return errRolledBack
	})
	if !errors.Is(err, errRolledBack) {
		return err
	}
	r.between()
	return r.DB.Update(ctx, fn)
}

var retried = URI{Scope: "repo", RunID: "run1", Stage: "plan", Name: "plan"}

func openState(t *testing.T, dir string) (*tier1.DB, *segment.Log) {
	t.Helper()
	db, err := tier1.OpenSQLite(t.Context(), filepath.Join(dir, "state.db"), 0)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the database: %v", err)
		}
	})
	log, err := Recover(t.Context(), db, dir)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Errorf("close the log: %v", err)
		}
	})
	return db, log
}

func mustCommit(t *testing.T, store *Store, uri URI) {
	t.Helper()
	if _, err := store.Commit(t.Context(), Change{URI: uri, Content: []byte("text\n")}); err != nil {
		t.Fatalf("commit %s: %v", uri, err)
	}
}

func TestACommitWhoseTransactionRunsAgainAppendsItsRecordOnce(t *testing.T) {
	db, log := openState(t, t.TempDir())
	mustCommit(t, &Store{db: retrying{DB: db, between: func() {}}, log: log}, retried)
	records := 0
	err := log.Scan(segment.Location{}, func(segment.Location, segment.Record) error {
		records++
		return nil
	})
	manifest, manifestErr := log.Manifest()
	if err != nil || manifestErr != nil || records != 1 || manifest.Number != 1 {
		t.Fatalf("%d records under manifest %d, %v, %v; want one of each", records, manifest.Number, err, manifestErr)
	}
}

func TestACommitThatRunsAgainKeepsTheCheckpointOfALaterWriter(t *testing.T) {
	db, log := openState(t, t.TempDir())
	other := URI{Scope: "repo", RunID: "run1", Stage: "plan", Name: "other"}
	between := func() { mustCommit(t, New(db, log, nil), other) }
	mustCommit(t, &Store{db: retrying{DB: db, between: between}, log: log}, retried)
	var saved uint64
	err := db.View(t.Context(), func(tx *sql.Tx) (err error) {
		saved, err = checkpoint(t.Context(), tx)
		return err
	})
	if err != nil || saved != 2 {
		t.Fatalf("checkpoint = %d, %v; want 2, the manifest of the later writer", saved, err)
	}
}
