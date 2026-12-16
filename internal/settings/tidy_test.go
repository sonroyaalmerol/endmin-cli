package settings_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/housekeep"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const week = 7 * 24 * time.Hour

func savedSession(t *testing.T, store *settings.SessionStore, title string) string {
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
	store := &settings.SessionStore{Dir: t.TempDir()}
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
	packed := path + housekeep.Suffix
	if _, err := os.Stat(path); err == nil {
		t.Fatal("the plain session is still there")
	}
	after, err := store.List("/work", false)
	if err != nil || len(after) != 1 {
		t.Fatalf("list = %+v, %v", after, err)
	}
	if got := after[0]; got.Path != packed || got.Title != "título final" || got.ID != before[0].ID || !got.Modified.Equal(before[0].Modified) {
		t.Fatalf("listed %+v, before %+v", got, before[0])
	}
	if again, err := store.Tidy(t.Context(), later, week, 0); err != nil || again != (housekeep.Freed{}) {
		t.Fatalf("tidied twice: %+v, %v", again, err)
	}
	// Whoever listed it before it was compressed has the plain path.
	for _, name := range []string{path, packed} {
		if log, err := store.Read(name); err != nil || len(log.Blocks) != 1 {
			t.Fatalf("read %s: %+v, %v", name, log, err)
		}
	}
	journal, log, err := store.Open(packed)
	if err != nil || len(log.Blocks) != 1 || journal.Path() != path {
		t.Fatalf("open: %+v, %v", log, err)
	}
	if freed, err := store.Tidy(t.Context(), later, week, week); err != nil || freed != (housekeep.Freed{}) {
		t.Fatalf("an open session was tidied: %+v, %v", freed, err)
	}
	if err := journal.AppendBlock(json.RawMessage(`{"text":"more"}`)); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	if log, err := store.Read(path); err != nil || len(log.Blocks) != 2 {
		t.Fatalf("after resuming: %+v, %v", log, err)
	}
	if _, err := os.Stat(packed); err == nil {
		t.Fatal("the compressed copy stayed behind")
	}
}

func TestSessionsAreDeletedOnlyWithALimit(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	path := savedSession(t, store, "old")
	later := time.Now().Add(1000 * week)
	if freed, err := store.Tidy(t.Context(), later, 0, 0); err != nil || freed != (housekeep.Freed{}) {
		t.Fatalf("without a limit: %+v, %v", freed, err)
	}
	if freed, err := store.Tidy(t.Context(), later, week, 2*week); err != nil || freed.Removed != 1 {
		t.Fatalf("with a limit: %+v, %v", freed, err)
	}
	for _, name := range []string{path, path + ".lock"} {
		if _, err := os.Stat(name); err == nil {
			t.Fatalf("%s stayed behind", name)
		}
	}
}
