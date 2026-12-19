package core

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/housekeeping"
	"github.com/sonroyaalmerol/endmin-cli/internal/rfc"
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
	conversations := filepath.Join(dir, "agy", "gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(conversations, 0o700); err != nil {
		t.Fatal(err)
	}
	const (
		unused  = "00000000-0000-4000-8000-000000000001"
		resumed = "00000000-0000-4000-8000-000000000002"
		writing = "00000000-0000-4000-8000-000000000003"
		missing = "00000000-0000-4000-8000-000000000004"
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
	put(writing+".db", "x", now)
	put(writing+".db-wal", "x", now)
	housekeeping.NoteUnused(dir, c.opts.logger, []string{unused, resumed, writing, missing, "--older-than=0s"})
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
