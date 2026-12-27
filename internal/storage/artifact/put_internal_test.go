package artifact

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
)

func mustPut(t *testing.T, db database, writer *Writer, content string) {
	t.Helper()
	err := db.Update(t.Context(), func(tx *sql.Tx) error {
		return writer.PutIn(t.Context(), tx, retried, []byte(content))
	})
	if err != nil {
		t.Fatalf("put %s: %v", retried, err)
	}
}

func recordCount(t *testing.T, log *segment.Log) int {
	t.Helper()
	records := 0
	err := log.Scan(segment.Location{}, func(segment.Location, segment.Record) error {
		records++
		return nil
	})
	if err != nil {
		t.Fatalf("scan the log: %v", err)
	}
	return records
}

func mustRead(t *testing.T, store *Store, rev int64) Document {
	t.Helper()
	document, err := store.Read(t.Context(), retried, rev)
	if err != nil {
		t.Fatalf("read revision %d: %v", rev, err)
	}
	return document
}

func TestAPutWhoseTransactionRunsAgainAppendsItsRecordOnce(t *testing.T) {
	db, log := openState(t, t.TempDir())
	store := New(db, log, nil)
	mustPut(t, retrying{DB: db, between: func() {}}, store.Writer(), "text\n")
	if count := recordCount(t, log); count != 1 {
		t.Errorf("%d records, want 1 for one put", count)
	}
	if document := mustRead(t, store, 0); document.Rev != 1 || string(document.Content) != "text\n" {
		t.Errorf("read revision %d %q, want revision 1 of the put", document.Rev, document.Content)
	}
}

func TestAPutThatRunsAgainAfterAnotherWriterTakesTheNextRevision(t *testing.T) {
	db, log := openState(t, t.TempDir())
	store := New(db, log, nil)
	between := func() { mustPut(t, db, store.Writer(), "other\n") }
	mustPut(t, retrying{DB: db, between: between}, store.Writer(), "text\n")
	first, latest := mustRead(t, store, 1), mustRead(t, store, 0)
	if string(first.Content) != "other\n" || latest.Rev != 2 || string(latest.Content) != "text\n" {
		t.Errorf("revision 1 %q, latest %d %q; want the other writer and then this put", first.Content, latest.Rev, latest.Content)
	}
}

func TestPuttingAURIWithAnEscapingPartAppendsNothing(t *testing.T) {
	db, log := openState(t, t.TempDir())
	writer := New(db, log, nil).Writer()
	err := db.Update(t.Context(), func(tx *sql.Tx) error {
		return writer.PutIn(t.Context(), tx, URI{Scope: "repo", RunID: "..", Stage: "plan", Name: "plan"}, []byte("text\n"))
	})
	if count := recordCount(t, log); !errors.Is(err, ErrBadURI) || count != 0 {
		t.Errorf("%v with %d records, want ErrBadURI and none", err, count)
	}
}

func matches(t *testing.T, db database, word string) int {
	t.Helper()
	count := 0
	err := db.View(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM artifacts_fts WHERE artifacts_fts MATCH ?`, word).Scan(&count)
	})
	if err != nil {
		t.Fatalf("search for %q: %v", word, err)
	}
	return count
}

func TestPuttingAgainAddsARevisionAndReplacesTheSearchText(t *testing.T) {
	db, log := openState(t, t.TempDir())
	store := New(db, log, nil)
	writer := store.Writer()
	mustPut(t, db, writer, "apricot\n")
	mustPut(t, db, writer, "banana\n")
	first, latest := mustRead(t, store, 1), mustRead(t, store, 0)
	if string(first.Content) != "apricot\n" || latest.Rev != 2 || string(latest.Content) != "banana\n" {
		t.Errorf("revision 1 %q, latest %d %q; want both puts in order", first.Content, latest.Rev, latest.Content)
	}
	if old, current := matches(t, db, "apricot"), matches(t, db, "banana"); old != 0 || current != 1 {
		t.Errorf("%d matches for the old text and %d for the new, want only the latest searchable", old, current)
	}
}

func TestRemovingAnArtifactDropsItsRevisionsAndSearchText(t *testing.T) {
	db, log := openState(t, t.TempDir())
	store := New(db, log, nil)
	writer := store.Writer()
	mustPut(t, db, writer, "apricot\n")
	mustPut(t, db, writer, "banana\n")
	if err := db.Update(t.Context(), func(tx *sql.Tx) error { return store.RemoveIn(t.Context(), tx, retried) }); err != nil {
		t.Fatalf("remove: %v", err)
	}
	for _, rev := range []int64{0, 1, 2} {
		if _, err := store.Read(t.Context(), retried, rev); !errors.Is(err, ErrNotFound) {
			t.Errorf("read revision %d = %v, want ErrNotFound after removal", rev, err)
		}
	}
	if count := matches(t, db, "banana"); count != 0 {
		t.Errorf("%d matches, want a removed artifact out of the search", count)
	}
}
