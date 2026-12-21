package sessions_test

import (
	"encoding/json"
	"errors"
	"fmt"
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

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(line); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func raw(value string) json.RawMessage {
	return json.RawMessage(value)
}

func TestJournalRepairsATornTail(t *testing.T) {
	tests := []struct {
		name string
		tail string
	}{
		{name: "without a newline", tail: `{"type":"block","t":"2026-01-01T00`},
		{name: "invalid json", tail: `{"type":oops}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newStore(t)
			journal, err := store.Create(t.TempDir(), nil, "title")
			if err != nil {
				t.Fatal(err)
			}
			if err := journal.AppendBlock(raw(`{"kind":"user","text":"first"}`)); err != nil {
				t.Fatal(err)
			}
			path := journal.Path()
			if err := journal.Close(false); err != nil {
				t.Fatal(err)
			}
			appendLine(t, path, tt.tail)
			reopened, log, err := sessions.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(log.Blocks) != 1 {
				t.Fatalf("blocks = %d, want 1", len(log.Blocks))
			}
			if err := reopened.AppendBlock(raw(`{"kind":"user","text":"second"}`)); err != nil {
				t.Fatal(err)
			}
			if err := reopened.Close(true); err != nil {
				t.Fatal(err)
			}
			log, err = sessions.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(log.Blocks) != 2 {
				t.Fatalf("blocks after repair = %d, want 2", len(log.Blocks))
			}
			if !log.Clean {
				t.Fatal("the repaired journal must close cleanly")
			}
		})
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
	path := journal.Path()
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	log, err := sessions.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !log.Interrupted {
		t.Fatal("a turn without an end record must be interrupted")
	}
	if !log.Clean {
		t.Fatal("close must be recorded")
	}
}

func TestListFiltersSortsAndReportsInUse(t *testing.T) {
	store := newStore(t)
	cwdA := t.TempDir()
	cwdB := t.TempDir()
	older, err := store.Create(cwdA, nil, "older session")
	if err != nil {
		t.Fatal(err)
	}
	newer, err := store.Create(cwdA, nil, "newer session")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Create(cwdB, nil, "other session")
	if err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(filepath.Dir(older.Path()), "stray.lock")
	if err := os.WriteFile(stray, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := other.Close(true); err != nil {
		t.Fatal(err)
	}
	if err := older.Close(true); err != nil {
		t.Fatal(err)
	}
	if err := newer.TurnStart(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	if err := os.Chtimes(older.Path(), base, base); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newer.Path(), base.Add(time.Minute), base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	infos, err := store.List(cwdA, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 || !infos[0].InUse || infos[1].InUse {
		t.Fatalf("in use report = %+v", infos)
	}
	if infos[0].Path != newer.Path() || infos[1].Path != older.Path() {
		t.Fatalf("order = %q, %q", infos[0].Path, infos[1].Path)
	}
	if infos[0].Title != "newer session" || infos[0].Cwd != cwdA || infos[0].Size == 0 {
		t.Fatalf("info = %+v", infos[0])
	}
	all, err := store.List(cwdA, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("all infos = %d, want 3", len(all))
	}
	latest, err := store.Latest(cwdA)
	if err != nil {
		t.Fatal(err)
	}
	if latest == nil || latest.Path != newer.Path() {
		t.Fatalf("latest = %+v", latest)
	}
	empty, err := store.Latest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if empty != nil {
		t.Fatalf("latest = %+v, want nil", empty)
	}
	if err := newer.Close(true); err != nil {
		t.Fatal(err)
	}
}

func TestListDoesNotCreateLockFiles(t *testing.T) {
	store := newStore(t)
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "idle session")
	if err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	// An unlocked journal must be reported as free without the probe taking or
	// creating the lock file: listing is a read-only operation.
	lockPath := path + ".lock"
	if err := os.Remove(lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	infos, err := store.List(cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].InUse {
		t.Fatalf("infos = %+v, want one idle session", infos)
	}
	latest, err := store.Latest(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if latest == nil || latest.InUse {
		t.Fatalf("latest = %+v, want an idle session", latest)
	}
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("List/Latest created the lock file: stat = %v", err)
	}
}

func TestListCapsAt500(t *testing.T) {
	store := newStore(t)
	cwd := t.TempDir()
	dir := filepath.Join(store.Dir, "--"+strings.NewReplacer("/", "-", `\`, "-", ":", "").Replace(strings.TrimLeft(cwd, `/\`))+"--")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	header, err := json.Marshal(map[string]any{
		"type":    "header",
		"v":       1,
		"id":      "id",
		"created": time.Now().UTC(),
		"cwd":     cwd,
		"title":   "title",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 510 {
		path := filepath.Join(dir, fmt.Sprintf("session-%03d.jsonl", i))
		if err := os.WriteFile(path, append(header, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	infos, err := store.List(cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 500 {
		t.Fatalf("infos = %d, want 500", len(infos))
	}
}

func TestJournalSetNameTruncates(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create(t.TempDir(), nil, "short")
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 200)
	if err := journal.SetName(long); err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if err := journal.Close(false); err != nil {
		t.Fatal(err)
	}
	log, err := sessions.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(log.Header.Title)) != 120 {
		t.Fatalf("title length = %d, want 120", len([]rune(log.Header.Title)))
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
