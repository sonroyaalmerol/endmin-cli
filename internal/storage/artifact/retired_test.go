package artifact_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

func TestReadingARetiredRevisionWithoutAnArchiveReportsIt(t *testing.T) {
	dir := t.TempDir()
	db, err := tier1.OpenSQLite(t.Context(), filepath.Join(dir, "state.db"), 0)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	log, err := segment.Open(dir, segment.Options{SegmentBytes: 1})
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	t.Cleanup(func() {
		if err := errors.Join(log.Close(), db.Close()); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	store := artifact.New(db, log, nil)
	commit(t, store, artifact.Change{URI: plan, Content: []byte("one\n")})
	commit(t, store, artifact.Change{URI: plan, Content: []byte("two\n"), ExpectedRev: 1})
	if err := log.Retire([]uint64{1}); err != nil {
		t.Fatalf("retire: %v", err)
	}

	_, err = store.Read(t.Context(), plan, 1)

	if !errors.Is(err, segment.ErrRetired) {
		t.Fatalf("reading a retired revision gave %v, expected ErrRetired", err)
	}
}
