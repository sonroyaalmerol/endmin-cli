package storage_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
)

func openEngine(t *testing.T, agentDir string) *storage.Engine {
	t.Helper()
	engine, err := storage.OpenEngine(t.Context(), agentDir)
	if err != nil {
		t.Fatalf("open the engine: %v", err)
	}
	return engine
}

func closeEngine(t *testing.T, engine *storage.Engine) {
	t.Helper()
	if err := engine.Close(); err != nil {
		t.Fatalf("close the engine: %v", err)
	}
}

func commit(t *testing.T, engine *storage.Engine, uri artifact.URI, expected int64, content string) {
	t.Helper()
	change := artifact.Change{URI: uri, ExpectedRev: expected, Content: []byte(content)}
	if _, err := engine.Artifacts.Commit(t.Context(), change); err != nil {
		t.Fatalf("commit %q: %v", content, err)
	}
}

func TestCommitsLostFromTheIndexComeBackFromTheSegmentsOnOpen(t *testing.T) {
	agentDir := t.TempDir()
	uri := artifact.URI{Scope: "repo", RunID: "run1", Stage: "plan", Name: "plan"}
	engine := openEngine(t, agentDir)
	commit(t, engine, uri, 0, "# first\n")
	commit(t, engine, uri, 1, "# second\n")
	closeEngine(t, engine)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.RemoveAll(filepath.Join(agentDir, "storage", "state.db"+suffix)); err != nil {
			t.Fatal(err)
		}
	}

	reopened := openEngine(t, agentDir)
	defer closeEngine(t, reopened)
	latest, err := reopened.Artifacts.Read(t.Context(), uri, 0)
	if err != nil || latest.Rev != 2 || string(latest.Content) != "# second\n" {
		t.Fatalf("latest = %d %q, %v; want revision 2 replayed from the segments", latest.Rev, latest.Content, err)
	}
	first, err := reopened.Artifacts.Read(t.Context(), uri, 1)
	if err != nil || string(first.Content) != "# first\n" {
		t.Fatalf("revision 1 = %q, %v; want the history replayed too", first.Content, err)
	}
	var found int
	err = reopened.DB.View(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM artifacts_fts WHERE artifacts_fts MATCH 'second'`).Scan(&found)
	})
	if err != nil || found != 1 {
		t.Fatalf("search found %d, %v; want the replayed content searchable", found, err)
	}
}
