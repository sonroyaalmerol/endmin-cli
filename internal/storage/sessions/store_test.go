package sessions_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
)

func newStore(t *testing.T) *sessions.Store {
	t.Helper()
	return &sessions.Store{Dir: filepath.Join(t.TempDir(), "sessions")}
}

func raw(value string) json.RawMessage {
	return json.RawMessage(value)
}

func writeLegacy(t *testing.T, store *sessions.Store, name, content string) string {
	t.Helper()
	path := filepath.Join(store.Dir, "--work--", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const legacyHeader = `{"type":"header","t":"2026-01-01T00:00:00Z","v":1,"id":"abc","created":"2026-01-01T00:00:00Z","cwd":"/work","title":"old"}` + "\n" +
	`{"type":"block","t":"2026-01-02T00:00:00Z","block":{"kind":"user","text":"first"}}` + "\n"

func TestAnImportedJournalKeepsItsTimeAndGoesOnPastATornTail(t *testing.T) {
	tails := map[string]string{
		"without a newline": `{"type":"block","t":"2026-01-01T00`,
		"invalid json":      `{"type":oops}` + "\n",
	}
	for name, tail := range tails {
		t.Run(name, func(t *testing.T) {
			store := newStore(t)
			legacy := writeLegacy(t, store, "20260101T000000Z_abc.jsonl", legacyHeader+tail)
			infos, err := store.List("/work", false)
			if err != nil || len(infos) != 1 {
				t.Fatalf("list = %+v, %v; want the imported session", infos, err)
			}
			if want := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC); infos[0].ID != "abc" || infos[0].Title != "old" || !infos[0].Modified.Equal(want) {
				t.Fatalf("listed %+v; want abc, old, modified at its last record %v", infos[0], want)
			}
			if _, err := os.Stat(legacy); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("legacy journal stat = %v; want it removed after the import", err)
			}
			journal, _, err := sessions.Open(infos[0].Path)
			if err != nil {
				t.Fatal(err)
			}
			if err := journal.AppendBlock(raw(`{"kind":"user","text":"second"}`)); err != nil {
				t.Fatal(err)
			}
			if err := journal.Close(true); err != nil {
				t.Fatal(err)
			}
			log, err := sessions.Read(infos[0].Path)
			if err != nil || len(log.Blocks) != 2 || !log.Clean {
				t.Fatalf("read = %+v, %v; want both blocks and a clean close", log, err)
			}
		})
	}
}

func TestAJournalWithoutAHeaderIsImportedButNotListed(t *testing.T) {
	store := newStore(t)
	legacy := writeLegacy(t, store, "1_broken.jsonl", "not a header\n")
	infos, err := store.List("/work", true)
	if err != nil || len(infos) != 0 {
		t.Fatalf("list = %+v, %v; want nothing listed", infos, err)
	}
	if _, err := os.Stat(legacy); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("legacy journal stat = %v; want it imported", err)
	}
	if _, err := sessions.Read(filepath.Join(store.Dir, "broken")); !errors.Is(err, sessions.ErrInvalid) {
		t.Fatalf("read = %v, want ErrInvalid: its bytes are kept", err)
	}
}

func TestJournalInterruptedAndClean(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create(t.TempDir(), nil, "title")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.TurnStart(); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(false); err != nil {
		t.Fatal(err)
	}
	log, err := sessions.Read(journal.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !log.Interrupted || log.Clean {
		t.Fatalf("log = %+v, want interrupted and not clean", log)
	}
	reopened, _, err := sessions.Open(journal.Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.TurnEnd(); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(true); err != nil {
		t.Fatal(err)
	}
	log, err = sessions.Read(journal.Path())
	if err != nil {
		t.Fatal(err)
	}
	if log.Interrupted || !log.Clean {
		t.Fatalf("log = %+v, want clean and not interrupted", log)
	}
}

func TestListFiltersSortsAndReportsInUse(t *testing.T) {
	store := newStore(t)
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { clock = clock.Add(time.Minute); return clock }
	create := func(cwd, title string) *sessions.Journal {
		journal, err := store.Create(cwd, nil, title)
		if err != nil {
			t.Fatal(err)
		}
		return journal
	}
	older := create("/work", "older")
	if err := older.Close(true); err != nil {
		t.Fatal(err)
	}
	newer := create("/work", "newer")
	other := create("/elsewhere", "other")
	if err := other.Close(true); err != nil {
		t.Fatal(err)
	}

	infos, err := store.List("/work", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 || infos[0].Title != "newer" || infos[1].Title != "older" {
		t.Fatalf("infos = %+v, want newer then older of /work", infos)
	}
	if !infos[0].InUse || infos[1].InUse {
		t.Fatalf("in use = %v, %v; want only the open one", infos[0].InUse, infos[1].InUse)
	}
	if _, _, err := sessions.Open(newer.Path()); !errors.Is(err, sessions.ErrInUse) {
		t.Fatalf("open of an open journal = %v, want ErrInUse", err)
	}
	all, err := store.List("/work", true)
	if err != nil || len(all) != 3 {
		t.Fatalf("all = %+v, %v; want 3", all, err)
	}
	if err := newer.Close(true); err != nil {
		t.Fatal(err)
	}
}

func TestAnImportedJournalIsPackedIntoASegment(t *testing.T) {
	store := newStore(t)
	writeLegacy(t, store, "1_abc.jsonl", legacyHeader)
	if _, err := store.List("/work", false); err != nil {
		t.Fatal(err)
	}
	packed, err := filepath.Glob(filepath.Join(filepath.Dir(store.Dir), "storage", "streams", "segments", "*.zst"))
	if err != nil || len(packed) == 0 {
		t.Fatalf("segments = %v, %v; want the imported journal compressed", packed, err)
	}
}

func TestListDoesNotCreateLockFiles(t *testing.T) {
	store := newStore(t)
	writeLegacy(t, store, "1_abc.jsonl", legacyHeader)
	infos, err := store.List("/work", false)
	if err != nil || len(infos) != 1 || infos[0].InUse {
		t.Fatalf("infos = %+v, %v; want the one idle session, so that its lock is probed", infos, err)
	}
	locks, err := filepath.Glob(filepath.Join(store.Dir, "*.lock"))
	if err != nil || len(locks) != 0 {
		t.Fatalf("locks = %v, %v; want none after listing", locks, err)
	}
}

func TestListCapsAt500(t *testing.T) {
	store := newStore(t)
	for i := range 501 {
		writeLegacy(t, store, fmt.Sprintf("1_%d.jsonl", i),
			strings.Replace(legacyHeader, `"id":"abc"`, fmt.Sprintf(`"id":"%d"`, i), 1))
	}
	infos, err := store.List("/work", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 500 {
		t.Fatalf("infos = %d, want 500", len(infos))
	}
}

func TestJournalSetNameTruncates(t *testing.T) {
	store := newStore(t)
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "short")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.SetName(strings.Repeat("x", 200)); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(false); err != nil {
		t.Fatal(err)
	}
	log, err := sessions.Read(journal.Path())
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(log.Header.Title)) != 120 {
		t.Fatalf("title length = %d, want 120", len([]rune(log.Header.Title)))
	}
	infos, err := store.List(cwd, false)
	if err != nil || len(infos) != 1 || infos[0].Title != log.Header.Title {
		t.Fatalf("list = %+v, %v; want the new title", infos, err)
	}
}

func TestLatestFollowsMigratedHome(t *testing.T) {
	store := newStore(t)
	home := t.TempDir()
	alias := filepath.Join(t.TempDir(), "old-home")
	if err := os.Symlink(home, alias); err != nil {
		t.Skip(err)
	}
	j, err := store.Create(alias, nil, "migrated")
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Close(true); err != nil {
		t.Fatal(err)
	}
	latest, err := store.Latest(home)
	if err != nil || latest == nil || latest.Path != j.Path() {
		t.Fatalf("latest = %+v, %v", latest, err)
	}
}
