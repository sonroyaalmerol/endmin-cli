package sessions

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAJournalWithoutAHeaderKeepsItsBytesOnImport(t *testing.T) {
	store := &Store{Dir: filepath.Join(t.TempDir(), "sessions")}
	if err := os.MkdirAll(store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const content = "not a header\n"
	if err := os.WriteFile(filepath.Join(store.Dir, "1_broken.jsonl"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	log, err := store.open()
	if err != nil {
		t.Fatal(err)
	}
	size, err := log.Size(streamID("broken"))
	if err := errors.Join(err, log.Close()); err != nil {
		t.Fatal(err)
	}
	if size != int64(len(content)) {
		t.Fatalf("kept %d bytes, want all %d: an unreadable journal is not data to drop", size, len(content))
	}
}

func TestJournalStopsAfterWriteError(t *testing.T) {
	store := &Store{Dir: filepath.Join(t.TempDir(), "sessions")}
	journal, err := store.Create(t.TempDir(), nil, "title")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendBlock(json.RawMessage(`{"kind":"user","text":"first"}`)); err != nil {
		t.Fatal(err)
	}
	broken := errors.New("disk is full")
	write, failed := journal.write, false
	journal.write = func(line, meta []byte, at time.Time) error {
		if !failed {
			failed = true
			return broken
		}
		return write(line, meta, at)
	}
	if err := journal.AppendBlock(json.RawMessage(`{"kind":"user","text":"second"}`)); !errors.Is(err, broken) {
		t.Fatalf("append = %v, want the write failure", err)
	}
	if err := journal.TurnStart(); !errors.Is(err, broken) {
		t.Fatalf("append after a failure = %v, want the same failure", err)
	}
	if err := journal.Close(true); !errors.Is(err, broken) {
		t.Fatalf("close = %v, want the write failure", err)
	}
	log, err := Read(journal.Path())
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Blocks) != 1 || log.Interrupted || log.Clean {
		t.Fatalf("log = %+v, want only what came before the failure", log)
	}
}
