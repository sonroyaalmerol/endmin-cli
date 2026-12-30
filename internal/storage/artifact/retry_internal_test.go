package artifact

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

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

func openState(t *testing.T) *tier1.DB {
	t.Helper()
	db, err := tier1.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "state.db"), 0)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the database: %v", err)
		}
	})
	return db
}

func mustCommit(t *testing.T, store *Store, uri URI) {
	t.Helper()
	if _, err := store.Commit(t.Context(), Change{URI: uri, Content: []byte("text\n")}); err != nil {
		t.Fatalf("commit %s: %v", uri, err)
	}
}

func TestACommitWhoseTransactionRunsAgainAppendsItsRecordOnce(t *testing.T) {
	db := openState(t)
	mustCommit(t, &Store{db: retrying{DB: db, between: func() {}}}, retried)
	if records := recordCount(t, db); records != 1 {
		t.Fatalf("%d records, want one", records)
	}
}

func TestACommitThatRunsAgainAfterAnotherWriterIsRefused(t *testing.T) {
	db := openState(t)
	between := func() { mustCommit(t, New(db), retried) }
	store := &Store{db: retrying{DB: db, between: between}}
	if _, err := store.Commit(t.Context(), Change{URI: retried, Content: []byte("late\n")}); !errors.Is(err, ErrRevConflict) {
		t.Fatalf("commit = %v, want ErrRevConflict", err)
	}
}
