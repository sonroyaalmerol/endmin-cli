package core

import (
	"context"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func newHomeCore(t *testing.T, home string) *Core {
	t.Helper()
	opts := []Option{
		WithAgentDir(t.TempDir()),
		WithLogger(slog.New(slog.DiscardHandler)),
	}
	if home != "" {
		opts = append(opts, WithHome(home))
	}
	c, err := New(opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func TestHomeEnvIsolatesXDGDirs(t *testing.T) {
	home := t.TempDir()
	c := newHomeCore(t, home)
	env := c.homeEnv()
	want := map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"XDG_DATA_HOME":   filepath.Join(home, ".local", "share"),
		"XDG_CACHE_HOME":  filepath.Join(home, ".cache"),
		"XDG_STATE_HOME":  filepath.Join(home, ".local", "state"),
	}
	got := map[string]string{}
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, tracked := want[key]; tracked {
			got[key] = value
		}
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}
}

func TestSubprocessEnvWithoutHomeIsUnchanged(t *testing.T) {
	c := newHomeCore(t, "")
	if got := c.subprocessEnv(nil); got != nil {
		t.Fatalf("subprocessEnv(nil) = %v, want nil", got)
	}
	if got := c.homeEnv(); got != nil {
		t.Fatalf("homeEnv = %v, want nil", got)
	}
	if runner := c.runner(); runner != nil {
		t.Fatalf("runner = %T, want the engine default", runner)
	}
}

func TestSubprocessEnvReplacesProcessHome(t *testing.T) {
	home := t.TempDir()
	newHomeCore(t, home)
	env := withHomeEnv([]string{"PATH=/bin", "HOME=/operator", "HOME=/operator-again", "OTHER=1"}, home)
	count := 0
	for _, entry := range env {
		switch entry {
		case "PATH=/bin", "OTHER=1":
			continue
		}
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("malformed entry %q", entry)
		}
		if key == "HOME" {
			count++
			if value != home {
				t.Fatalf("HOME entry = %q, want %q", entry, home)
			}
			continue
		}
		if !strings.HasPrefix(key, "XDG_") {
			t.Fatalf("unexpected entry %q", entry)
		}
	}
	if count != 1 {
		t.Fatalf("HOME appears %d times, want 1", count)
	}
}

func TestWorkerRunnerUsesTenantHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX sh")
	}
	home := t.TempDir()
	c := newHomeCore(t, home)
	runner := c.runner()
	if runner == nil {
		t.Fatal("runner is nil with an explicit home")
	}
	result, err := runner.Run(context.Background(), "sh", []string{"-c", `printf '%s' "$HOME"`}, worker.RunOpts{}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Stdout != home {
		t.Fatalf("stdout = %q, want %q", result.Stdout, home)
	}
}
