//go:build unix

package settings

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func waitForText(t *testing.T, path, text string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(text)) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s never contained %q", path, text)
}

func TestJournalStopsAfterWriteError(t *testing.T) {
	store := &SessionStore{Dir: filepath.Join(t.TempDir(), "sessions")}
	journal, err := store.Create(t.TempDir(), nil, "title")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendBlock(json.RawMessage(`{"kind":"user","text":"first"}`)); err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	waitForText(t, path, "first")
	if err := journal.file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendBlock(json.RawMessage(`{"kind":"user","text":"second"}`)); err != nil {
		t.Fatal(err)
	}
	if err := journal.TurnStart(); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(false); err == nil {
		t.Fatal("close after a write failure must report the error")
	}
	log, err := ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Blocks) != 1 {
		t.Fatalf("blocks = %d, want 1", len(log.Blocks))
	}
	if log.Interrupted {
		t.Fatal("no turn record must be written after a failure")
	}
}
