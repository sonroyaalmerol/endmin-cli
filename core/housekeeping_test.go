package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/housekeeping"
	"github.com/sonroyaalmerol/endmin-cli/internal/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	rfctool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
)

type agyRecorder struct {
	mu    sync.Mutex
	calls [][]string
}

func (r *agyRecorder) Run(_ context.Context, name string, args []string, _ adapter.RunOpts, _ func(string)) (adapter.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]string{name}, args...))
	return adapter.Result{}, nil
}

func TestTidyAsksAgyToDeleteOnlyUnusedSessions(t *testing.T) {
	dir, runner := t.TempDir(), &agyRecorder{}
	c, err := New(WithAgentDir(dir), WithHome(t.TempDir()), WithRunner(runner), WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	closeAtEnd(t, c)
	conversations := filepath.Join(dir, "agy", "gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(conversations, 0o700); err != nil {
		t.Fatal(err)
	}
	const (
		unused  = "00000000-0000-4000-8000-000000000001"
		resumed = "00000000-0000-4000-8000-000000000002"
		writing = "00000000-0000-4000-8000-000000000003"
		missing = "00000000-0000-4000-8000-000000000004"
		opened  = "00000000-0000-4000-8000-000000000005"
	)
	put := func(name, text string, at time.Time) {
		path := filepath.Join(conversations, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	put(unused+".db", "x", now)
	put(resumed+".db", "x", now.Add(time.Hour))
	put(opened+".db", "x", now)
	put(writing+".db", "x", now)
	put(writing+".db-wal", "x", now)
	housekeeping.NoteUnused(dir, c.opts.logger, []string{unused, opened, resumed, writing, missing, "--older-than=0s"})
	housekeeping.NoteResumed(dir, c.opts.logger, opened)
	if err := housekeeping.WhenDue(t.Context(), c.housekeeping(), now); err != nil {
		t.Fatal(err)
	}
	want := []string{"agy", "--log-file", os.DevNull, "conversations", "clean", "--yes", unused}
	if len(runner.calls) != 1 || !slices.Equal(runner.calls[0], want) {
		t.Fatalf("calls = %q, want %q", runner.calls, want)
	}
	if data, err := os.ReadFile(housekeeping.UnusedPath(dir)); err != nil || strings.TrimSpace(string(data)) != "" {
		t.Fatalf("notes = %q, %v", data, err)
	}
	// Once a day is enough.
	housekeeping.NoteUnused(dir, c.opts.logger, []string{unused})
	if err := housekeeping.WhenDue(t.Context(), c.housekeeping(), now.Add(time.Hour)); err != nil || len(runner.calls) != 1 {
		t.Fatalf("tidied again after an hour: %q, %v", runner.calls, err)
	}
	if err := housekeeping.WhenDue(t.Context(), c.housekeeping(), now.Add(25*time.Hour)); err != nil || len(runner.calls) != 2 {
		t.Fatalf("did not tidy the next day: %q, %v", runner.calls, err)
	}
}

func TestTidyRemovesRFCNoOneReadsForAMonth(t *testing.T) {
	dir := t.TempDir()
	c, err := New(WithAgentDir(dir), WithHome(t.TempDir()), WithRunner(&agyRecorder{}), WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	closeAtEnd(t, c)
	texts := rfc.TextDir(rfctool.Dir(dir))
	if err := os.MkdirAll(texts, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, at := range map[string]time.Time{"rfc2616.txt": now.Add(-31 * 24 * time.Hour), "rfc9110.txt": now.Add(-time.Hour)} {
		path := filepath.Join(texts, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := housekeeping.Tidy(t.Context(), c.housekeeping(), now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(texts, "rfc2616.txt")); err == nil {
		t.Error("an RFC no one read for a month stayed")
	}
	if _, err := os.Stat(filepath.Join(texts, "rfc9110.txt")); err != nil {
		t.Errorf("an RFC read an hour ago went: %v", err)
	}
}

func TestTidyRemovesOldSessionsAndUnfinishedFiles(t *testing.T) {
	dir, runner := t.TempDir(), &agyRecorder{}
	c, err := New(WithAgentDir(dir), WithHome(t.TempDir()), WithRunner(runner), WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	closeAtEnd(t, c)
	now := time.Now()
	old := now.Add(-31 * 24 * time.Hour)
	put := func(at time.Time, path ...string) string {
		file := filepath.Join(append([]string{dir}, path...)...)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
		return file
	}
	const (
		idle  = "00000000-0000-4000-8000-000000000001"
		used  = "00000000-0000-4000-8000-000000000002"
		users = "00000000-0000-4000-8000-000000000003"
	)
	conversations := []string{"agy", "gemini", "antigravity-cli", "conversations"}
	put(old, append(conversations, idle+".db")...)
	put(now, append(conversations, used+".db")...)
	put(old, append(conversations, users+".db")...)
	for _, id := range []string{idle, used} {
		housekeeping.NoteSession(dir, c.opts.logger, id)
	}
	stale := []string{put(old, ".settings.json.123.tmp"), put(old, "runs", "a", ".meta.cbor.9.tmp"), put(old, "tmp", "spill", ".keep-77")}
	kept := []string{put(now, ".settings.json.124.tmp"), put(old, "notes.tmp"), put(old, "backups", ".x.1.tmp")}
	if _, err := housekeeping.Tidy(t.Context(), c.housekeeping(), now); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || runner.calls[0][len(runner.calls[0])-1] != idle {
		t.Fatalf("calls = %q, want only %s deleted", runner.calls, idle)
	}
	if data, err := os.ReadFile(housekeeping.SessionsPath(dir)); err != nil || strings.Contains(string(data), idle) || !strings.Contains(string(data), used) {
		t.Fatalf("notes = %q, %v", data, err)
	}
	for _, path := range stale {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s stayed: %v", path, err)
		}
	}
	for _, path := range kept {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s went: %v", path, err)
		}
	}
}

func TestTidyTakesTheOldestHistoryWhenItIsTooLarge(t *testing.T) {
	dir := t.TempDir()
	c, err := New(WithAgentDir(dir), WithHome(t.TempDir()), WithRunner(&agyRecorder{}), WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	closeAtEnd(t, c)
	now := time.Now()
	saved := &sessions.Store{Dir: filepath.Join(dir, "sessions")}
	put := func(seed byte, days int) string {
		saved.Now = func() time.Time { return now.AddDate(0, 0, -days) }
		journal, err := saved.Create("/work", nil, "kept")
		if err != nil {
			t.Fatal(err)
		}
		noise := make([]byte, 700<<10)
		if _, err := rand.NewChaCha8([32]byte{seed}).Read(noise); err != nil {
			t.Fatal(err)
		}
		block, err := json.Marshal(noise)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(journal.AppendBlock(block), journal.Close(true)); err != nil {
			t.Fatal(err)
		}
		return journal.Path()
	}
	oldest, newest := put(1, 5), put(2, 0)
	cfg := c.housekeeping()
	cfg.Duration = func(string) time.Duration { return 30 * 24 * time.Hour }
	limit := "0"
	cfg.Setting = func(key string) string {
		if key == "storage.max_mb" {
			return limit
		}
		return ""
	}
	there := func(path string) bool { _, err := sessions.Read(path); return err == nil }
	if _, err := housekeeping.Tidy(t.Context(), cfg, now); err != nil || !there(oldest) {
		t.Fatalf("a session went without a limit: %v", err)
	}
	limit = "1"
	if _, err := housekeeping.Tidy(t.Context(), cfg, now); err != nil || there(oldest) || !there(newest) {
		t.Fatalf("oldest there = %v, newest there = %v, %v", there(oldest), there(newest), err)
	}
}

// closeAtEnd closes the core before the test's directories are removed, which
// Windows refuses while one of their files is open.
func closeAtEnd(t *testing.T, c *Core) {
	t.Helper()
	t.Cleanup(func() {
		if err := c.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
}
