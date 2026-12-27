package cold

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

func openState(t *testing.T) *tier1.DB {
	t.Helper()
	db, err := tier1.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "state.db"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func closedState(t *testing.T) *tier1.DB {
	t.Helper()
	db := openState(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestASearchWithoutHitsReadsNoTitles(t *testing.T) {
	err := NewRecall(closedState(t), t.TempDir(), nil).fillTitles(t.Context(), nil)

	if err != nil {
		t.Fatalf("fill no titles: %v, expected the database to be left alone", err)
	}
}

func TestTitlesFromTheWordRankingAreNotReadAgain(t *testing.T) {
	db := openState(t)
	err := db.Update(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO artifacts_fts (uri, title, body) VALUES ('artifact://a', 'Plan', 'zebra')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	byWords, err := NewRecall(db, t.TempDir(), nil).rankByWords(t.Context(), "zebra", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	hits := fuse(byWords, []Hit{{URI: "artifact://a"}})

	err = NewRecall(db, t.TempDir(), nil).fillTitles(t.Context(), hits)

	if err != nil || len(hits) != 1 || hits[0].Title != "Plan" {
		t.Fatalf("hits %v, error %v, expected the title the word ranking read and no second read", hits, err)
	}
}
