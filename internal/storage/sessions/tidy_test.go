package sessions_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
)

const week = 7 * 24 * time.Hour

func savedSession(t *testing.T, store *sessions.Store, title string) string {
	t.Helper()
	journal, err := store.Create("/work", nil, "first title")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendBlock(json.RawMessage(`{"text":"` + strings.Repeat("hello ", 500) + `"}`)); err != nil {
		t.Fatal(err)
	}
	if err := journal.SetName(title); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	return journal.Path()
}

func TestACompressedSessionListsAndResumes(t *testing.T) {
	store := newStore(t)
	path := savedSession(t, store, "título final")
	before, err := store.List("/work", false)
	if err != nil || len(before) != 1 {
		t.Fatalf("list = %+v, %v", before, err)
	}
	later := time.Now().Add(week + time.Hour)
	freed, err := store.Tidy(t.Context(), later, week, 0)
	if err != nil || freed.Compressed != 1 {
		t.Fatalf("tidy = %+v, %v", freed, err)
	}
	after, err := store.List("/work", false)
	if err != nil || len(after) != 1 {
		t.Fatalf("list = %+v, %v", after, err)
	}
	if got := after[0]; got.Path != path || got.Title != "título final" || got.Size >= before[0].Size || !got.Modified.Equal(before[0].Modified) {
		t.Fatalf("listed %+v, before %+v; want it smaller and otherwise the same", got, before[0])
	}
	if again, err := store.Tidy(t.Context(), later, week, 0); err != nil || again != (storage.Freed{}) {
		t.Fatalf("tidied twice: %+v, %v", again, err)
	}
	journal, log, err := sessions.Open(path)
	if err != nil || len(log.Blocks) != 1 {
		t.Fatalf("open: %+v, %v", log, err)
	}
	if freed, err := store.Tidy(t.Context(), later, week, week); err != nil || freed != (storage.Freed{}) {
		t.Fatalf("an open session was tidied: %+v, %v", freed, err)
	}
	if err := journal.AppendBlock(json.RawMessage(`{"text":"more"}`)); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	if log, err := sessions.Read(path); err != nil || len(log.Blocks) != 2 {
		t.Fatalf("after resuming: %+v, %v", log, err)
	}
}

func TestSessionsAreDeletedOnlyWithALimit(t *testing.T) {
	store := newStore(t)
	path := savedSession(t, store, "old")
	later := time.Now().Add(1000 * week)
	if freed, err := store.Tidy(t.Context(), later, 0, 0); err != nil || freed != (storage.Freed{}) {
		t.Fatalf("without a limit: %+v, %v", freed, err)
	}
	if freed, err := store.Tidy(t.Context(), later, week, 2*week); err != nil || freed.Removed != 1 {
		t.Fatalf("with a limit: %+v, %v", freed, err)
	}
	if _, err := sessions.Read(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read after removal = %v, want not exist", err)
	}
	if locks, err := filepath.Glob(filepath.Join(store.Dir, "*.lock")); err != nil || len(locks) != 0 {
		t.Fatalf("locks = %v, %v; want none", locks, err)
	}
}

func TestSheddingASessionSparesTheOpenOne(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create("/work", nil, "open")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := store.Rotatable()
	if err != nil || len(kept) != 1 {
		t.Fatalf("rotatable = %+v, %v", kept, err)
	}
	if err := kept[0].Remove(); !errors.Is(err, storage.ErrInUse) {
		t.Fatalf("remove = %v, want ErrInUse while it is open", err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	if err := kept[0].Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(journal.Path() + ".lock"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("lock stat = %v, want it removed", err)
	}
	if left, err := store.List("/work", false); err != nil || len(left) != 0 {
		t.Fatalf("list = %+v, %v; want nothing left", left, err)
	}
}
