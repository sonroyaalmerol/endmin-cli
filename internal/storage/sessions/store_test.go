package sessions_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
)

func newStore(t *testing.T) *sessions.Store {
	t.Helper()
	return &sessions.Store{Dir: filepath.Join(t.TempDir(), "sessions")}
}

func addSessions(t *testing.T, store *sessions.Store, ids ...string) {
	t.Helper()
	log, err := stream.Open(filepath.Dir(store.Dir))
	must.OK(t, err)
	err = log.Update(func(w stream.Writer) error {
		for _, id := range ids {
			header, err := json.Marshal(sessions.Header{ID: id, Cwd: "/work"})
			if err != nil {
				return err
			}
			if err := w.SetMeta(stream.ID{Family: "sessions", Key: id}, header); err != nil {
				return err
			}
		}
		return nil
	})
	must.OK(t, errors.Join(err, log.Close()))
}

func TestJournalInterruptedAndClean(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create(t.TempDir(), nil, "title")
	must.OK(t, err)
	must.OK(t, journal.TurnStart())
	must.OK(t, journal.Close(false))
	log, err := sessions.Read(journal.Path())
	must.OK(t, err)
	if !log.Interrupted || log.Clean {
		t.Fatalf("log = %+v, want interrupted and not clean", log)
	}
	reopened, _, err := sessions.Open(journal.Path())
	must.OK(t, err)
	must.OK(t, reopened.TurnEnd())
	must.OK(t, reopened.Close(true))
	log, err = sessions.Read(journal.Path())
	must.OK(t, err)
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
		must.OK(t, err)
		return journal
	}
	older := create("/work", "older")
	must.OK(t, older.Close(true))
	newer := create("/work", "newer")
	other := create("/elsewhere", "other")
	must.OK(t, other.Close(true))

	infos, err := store.List("/work", false)
	must.OK(t, err)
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
	must.OK(t, newer.Close(true))
}

func TestListDoesNotCreateLockFiles(t *testing.T) {
	store := newStore(t)
	addSessions(t, store, "abc")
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
	ids := make([]string, 501)
	for i := range ids {
		ids[i] = strconv.Itoa(i)
	}
	addSessions(t, store, ids...)
	infos, err := store.List("/work", false)
	must.OK(t, err)
	must.Equal(t, len(infos), 500)
}

func TestJournalSetNameTruncates(t *testing.T) {
	store := newStore(t)
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "short")
	must.OK(t, err)
	must.OK(t, journal.SetName(strings.Repeat("x", 200)))
	must.OK(t, journal.Close(false))
	log, err := sessions.Read(journal.Path())
	must.OK(t, err)
	must.Equal(t, len([]rune(log.Header.Title)), 120)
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
	must.OK(t, err)
	must.OK(t, j.Close(true))
	latest, err := store.Latest(home)
	if err != nil || latest == nil || latest.Path != j.Path() {
		t.Fatalf("latest = %+v, %v", latest, err)
	}
}
