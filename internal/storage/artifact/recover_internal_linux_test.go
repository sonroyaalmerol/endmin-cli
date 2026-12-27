package artifact

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openFilesUnder(t *testing.T, dir string) (count int) {
	t.Helper()
	const descriptors = "/proc/self/fd"
	entries, err := os.ReadDir(descriptors)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(descriptors, entry.Name()))
		if err == nil && strings.HasPrefix(target, dir+string(filepath.Separator)) {
			count++
		}
	}
	return count
}

func TestARecoveryWhoseTransactionRunsAgainLeavesNoSegmentOpenBehind(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, first := openState(t, dir)
	mustCommit(t, New(db, first, nil), retried)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	err = db.Update(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `DELETE FROM kv_state WHERE bucket = ?`, checkpointBucket)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	log, err := Recover(t.Context(), retrying{DB: db, between: func() {}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	segments := filepath.Join(dir, "segments")
	if open := openFilesUnder(t, segments); open != 1 {
		t.Errorf("%d segment files open; want only the one the returned log replayed", open)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	if open := openFilesUnder(t, segments); open != 0 {
		t.Errorf("%d segment files open after closing the returned log; want none", open)
	}
}
