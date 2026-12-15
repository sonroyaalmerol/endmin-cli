package base_test

import (
	"errors"
	"fmt"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newDir(t *testing.T) *basepkg.ScratchDir {
	t.Helper()
	dir, err := basepkg.NewScratchDir(t.TempDir())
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

// TestNewCreatesPrivateDirectory checks the 0o700 scratch directory. POSIX
// permissions are advisory on Windows, where os.Stat reports a synthesised mode
// and Chmod cannot deny the owner, so the assertion only runs on Unix.
func TestNewCreatesPrivateDirectory(t *testing.T) {
	dir := newDir(t)
	info, err := os.Stat(dir.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatal("scratch path is not a directory")
	}
	if runtime.GOOS == "windows" {
		return
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("mode = %o, want 700", mode)
	}
}

// TestMap maps paths under the system temp directory into the scratch dir. The
// temp root is read from os.TempDir instead of a hardcoded /tmp so the same
// expectation holds on Windows, where the root is %TEMP%.
func TestMap(t *testing.T) {
	dir := newDir(t)
	temp := filepath.Clean(os.TempDir())
	outside := filepath.Join(filepath.VolumeName(temp)+string(filepath.Separator), "endmin-scratch-outside", "file.txt")
	tests := []struct {
		name string
		path string
		want string
		ok   bool
	}{
		{name: "tmp file", path: filepath.Join(temp, "endmin-scratch", "a.txt"), want: filepath.Join(dir.Path(), "endmin-scratch", "a.txt"), ok: true},
		{name: "tmp root", path: temp, want: dir.Path(), ok: true},
		{name: "nested tmp", path: filepath.Join(temp, "a", "b", "c"), want: filepath.Join(dir.Path(), "a", "b", "c"), ok: true},
		{name: "cleaned tmp", path: temp + string(filepath.Separator) + "a" + string(filepath.Separator) + ".." + string(filepath.Separator) + "b", want: filepath.Join(dir.Path(), "b"), ok: true},
		{name: "non tmp", path: outside, want: "", ok: false},
		{name: "escape", path: temp + string(filepath.Separator) + ".." + string(filepath.Separator) + "endmin-scratch-outside" + string(filepath.Separator) + "file.txt", want: "", ok: false},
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

// TestCloseRemovesNestedFilesWithReadOnlyDirs proves Close can recover from a
// read-only directory. Windows ACLs do not derive from the mode bits Chmod sets,
// so making a directory read-only there is a no-op and the recovery path cannot
// be exercised; the assertion is Unix only.
func TestCloseRemovesNestedFilesWithReadOnlyDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("read-only directories need POSIX permission bits")
	}
	parent := t.TempDir()
	dir, err := basepkg.NewScratchDir(parent)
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
	if err := basepkg.SweepScratch(parent); err != nil {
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
	if err := basepkg.SweepScratch(parent); err != nil {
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
	if err := basepkg.SweepScratch(parent); err != nil {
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
	if err := basepkg.SweepScratch(parent); err != nil {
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
	dir, err := basepkg.NewScratchDir(parent)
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

// deadPID returns the pid of a process that has already exited. The helper is
// the Go toolchain itself rather than `true`, because Windows has no `true`
// binary on PATH; asking the test binary to re-run a no-op instead keeps the
// helper portable without depending on an external shell.
func deadPID(t *testing.T) int {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^$")
	command.Env = append(os.Environ(), "ENDMIN_TEST_DEAD_PID=1")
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
	dir, err := basepkg.NewScratchDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := basepkg.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir.Path()); err != nil {
		t.Fatalf("the live dir was removed: %v", err)
	}
}
