//go:build unix

package scratch_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/scratch"
)

func newDir(t *testing.T) *scratch.Dir {
	t.Helper()
	dir, err := scratch.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func TestNewCreatesPrivateDirectory(t *testing.T) {
	dir := newDir(t)
	info, err := os.Stat(dir.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatal("scratch path is not a directory")
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("mode = %o, want 700", mode)
	}
}

func TestMap(t *testing.T) {
	dir := newDir(t)
	outside := filepath.Join(string(filepath.Separator), "endmin-scratch-outside", "file.txt")
	tests := []struct {
		name string
		path string
		want string
		ok   bool
	}{
		{name: "tmp file", path: "/tmp/endmin-scratch/a.txt", want: filepath.Join(dir.Path(), "endmin-scratch", "a.txt"), ok: true},
		{name: "tmp root", path: "/tmp", want: dir.Path(), ok: true},
		{name: "nested tmp", path: "/tmp/a/b/c", want: filepath.Join(dir.Path(), "a", "b", "c"), ok: true},
		{name: "cleaned tmp", path: "/tmp/a/../b", want: filepath.Join(dir.Path(), "b"), ok: true},
		{name: "non tmp", path: outside, want: "", ok: false},
		{name: "escape", path: "/tmp/../endmin-scratch-outside/file.txt", want: "", ok: false},
		{name: "already inside", path: filepath.Join(dir.Path(), "nested", "a.txt"), want: filepath.Join(dir.Path(), "nested", "a.txt"), ok: true},
		{name: "already inside root", path: dir.Path(), want: dir.Path(), ok: true},
		{name: "empty", path: "", want: "", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := dir.Map(tt.path)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("Map(%q) = %q, %v, want %q, %v", tt.path, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestCloseRemovesNestedFilesWithReadOnlyDirs(t *testing.T) {
	parent := t.TempDir()
	dir, err := scratch.New(parent)
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(dir.Path(), "readonly", "deep")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "file.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir.Path(), "readonly"), 0o500); err != nil {
		t.Fatal(err)
	}
	path := dir.Path()
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratch dir still exists: %v", err)
	}
	if err := dir.Close(); err != nil {
		t.Fatalf("second close = %v", err)
	}
}

func TestSweepRemovesDeadProcessDirs(t *testing.T) {
	parent := t.TempDir()
	pid := deadPID(t)
	dead := filepath.Join(parent, fmt.Sprintf("%d-stale", pid))
	live := filepath.Join(parent, fmt.Sprintf("%d-live", os.Getpid()))
	unrelated := filepath.Join(parent, "notapid-dir")
	for _, path := range []string{dead, live, unrelated} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dead, ".owner.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadFile := filepath.Join(parent, fmt.Sprintf("%d-file", pid))
	if err := os.WriteFile(deadFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := scratch.Sweep(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dead process dir still exists: %v", err)
	}
	for _, path := range []string{live, unrelated, deadFile} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed: %v", path, err)
		}
	}
}

func TestSweepKeepsFreshLocklessDir(t *testing.T) {
	parent := t.TempDir()
	pid := deadPID(t)
	fresh := filepath.Join(parent, fmt.Sprintf("%d-fresh", pid))
	stale := filepath.Join(parent, fmt.Sprintf("%d-stale", pid))
	for _, path := range []string{fresh, stale} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := scratch.Sweep(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh lockless dir was removed: %v", err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale lockless dir still exists: %v", err)
	}
}

func TestSweepRemovesUnlockedLockFileWithLivePID(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, fmt.Sprintf("%d-reused", os.Getpid()))
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, ".owner.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := scratch.Sweep(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unlocked dir with a live pid prefix still exists: %v", err)
	}
}

func TestSweepRemovesStalePendingDirs(t *testing.T) {
	parent := t.TempDir()
	pid := deadPID(t)
	stale := filepath.Join(parent, fmt.Sprintf(".pending-%d-stale", pid))
	fresh := filepath.Join(parent, fmt.Sprintf(".pending-%d-fresh", pid))
	for _, path := range []string{stale, fresh} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := scratch.Sweep(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh pending dir was removed: %v", err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale pending dir still exists: %v", err)
	}
}

func TestNewLeavesNoPendingDir(t *testing.T) {
	parent := t.TempDir()
	dir, err := scratch.New(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
	wantPrefix := fmt.Sprintf("%d-", os.Getpid())
	if base := filepath.Base(dir.Path()); !strings.HasPrefix(base, wantPrefix) {
		t.Fatalf("base name %q does not start with %q", base, wantPrefix)
	}
	if _, err := os.Stat(filepath.Join(dir.Path(), ".owner.lock")); err != nil {
		t.Fatalf("owner lock is missing: %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".pending-") {
			t.Fatalf("staging dir was left behind: %q", entry.Name())
		}
	}
}

func deadPID(t *testing.T) int {
	t.Helper()
	command := exec.Command("true")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	pid := command.Process.Pid
	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestSweepKeepsLiveDir(t *testing.T) {
	parent := t.TempDir()
	dir, err := scratch.New(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := scratch.Sweep(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir.Path()); err != nil {
		t.Fatalf("the live dir was removed: %v", err)
	}
}
