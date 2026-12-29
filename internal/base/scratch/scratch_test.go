package scratch_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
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
	escape, err := filepath.Rel(temp, outside)
	if err != nil {
		t.Fatal(err)
	}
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
		{name: "escape", path: temp + string(filepath.Separator) + escape, want: "", ok: false},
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

func useCacheHome(t *testing.T, home string) string {
	t.Helper()
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, home)
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return cacheDir
}

func closeDir(t *testing.T, dir *scratch.Dir) {
	t.Helper()
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
}

func assigned(value string, names ...string) []string {
	entries := make([]string, len(names))
	for i, name := range names {
		entries[i] = name + "=" + value
	}
	return entries
}

func takenTemp(t *testing.T) string {
	t.Helper()
	system := t.TempDir()
	for _, name := range scratch.TempEnv {
		t.Setenv(name, system)
	}
	t.Cleanup(func() { process.UseTemp("") })
	dir, err := scratch.TakeTemp()
	if err != nil {
		t.Fatal(err)
	}
	closeDir(t, dir)
	return dir.Path()
}

func TestCheckTempRedirectsUnsetAndEmptyVariablesToOneDirectoryUntilClosed(t *testing.T) {
	cacheDir := useCacheHome(t, t.TempDir())
	given := []string{"TMPDIR=" + t.TempDir(), "TMPDIR=", "GOTMPDIR="}
	env, dir, err := scratch.CheckTemp(given)
	if err != nil {
		t.Fatal(err)
	}
	if dir == nil {
		t.Fatal("got no directory, want one because no variable names one")
	}
	if parent, want := filepath.Dir(dir.Path()), filepath.Join(cacheDir, "endmin", "checktmp"); parent != want {
		t.Errorf("directory is in %s, want %s", parent, want)
	}
	if want := append(slices.Clone(given), assigned(dir.Path(), "TMPDIR", "TMP", "TEMP", "GOTMPDIR")...); !slices.Equal(env, want) {
		t.Errorf("env = %q, want %q", env, want)
	}
	if _, err := os.Stat(dir.Path()); err != nil {
		t.Errorf("directory is missing before Close: %v", err)
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir.Path()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat after Close = %v, want the directory removed", err)
	}
}

func TestCheckTempRedirectsTheDirectoriesOfTakeTemp(t *testing.T) {
	taken := takenTemp(t)
	useCacheHome(t, t.TempDir())
	given := append(assigned(taken, "TMPDIR", "TEMP", "GOTMPDIR"), "TMP="+filepath.Dir(taken)+string(filepath.Separator))
	env, dir, err := scratch.CheckTemp(given)
	if err != nil {
		t.Fatal(err)
	}
	if dir == nil {
		t.Fatal("got no directory, want one because TakeTemp paths are no override")
	}
	closeDir(t, dir)
	if want := append(slices.Clone(given), assigned(dir.Path(), "TMPDIR", "TMP", "TEMP", "GOTMPDIR")...); !slices.Equal(env, want) {
		t.Errorf("env = %q, want %q", env, want)
	}
}

func TestCheckTempKeepsADirectoryBelowOneOfTakeTemp(t *testing.T) {
	nested := filepath.Join(takenTemp(t), "sub")
	useCacheHome(t, t.TempDir())
	given := assigned(nested, "TMPDIR", "TMP", "TEMP", "GOTMPDIR")
	env, dir, err := scratch.CheckTemp(given)
	if err != nil {
		t.Fatal(err)
	}
	if dir != nil {
		t.Errorf("made %s, want no directory because %s is an explicit override", dir.Path(), nested)
	}
	if !slices.Equal(env, given) {
		t.Errorf("env = %q, want it unchanged as %q", env, given)
	}
}

func TestCheckTempCreatesNothingWhenEveryVariableIsExplicit(t *testing.T) {
	cacheDir := useCacheHome(t, t.TempDir())
	given := assigned(t.TempDir(), "TMPDIR", "TMP", "TEMP", "GOTMPDIR")
	env, dir, err := scratch.CheckTemp(given)
	if err != nil {
		t.Fatal(err)
	}
	if dir != nil {
		t.Errorf("made %s, want no directory beside explicit variables", dir.Path())
	}
	if !slices.Equal(env, given) {
		t.Errorf("env = %q, want it unchanged as %q", env, given)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "endmin")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat of the cache directory = %v, want nothing created", err)
	}
}

func TestCheckTempRedirectsOnlyTheVariablesLeftUnset(t *testing.T) {
	useCacheHome(t, t.TempDir())
	tests := []struct {
		explicit   string
		redirected []string
	}{
		{explicit: "GOTMPDIR", redirected: []string{"TMPDIR", "TMP", "TEMP"}},
		{explicit: "TMPDIR", redirected: []string{"TMP", "TEMP", "GOTMPDIR"}},
	}
	for _, tt := range tests {
		t.Run(tt.explicit, func(t *testing.T) {
			given := assigned(t.TempDir(), tt.explicit)
			env, dir, err := scratch.CheckTemp(given)
			if err != nil {
				t.Fatal(err)
			}
			if dir == nil {
				t.Fatalf("got no directory, want one for %q", tt.redirected)
			}
			closeDir(t, dir)
			if want := append(slices.Clone(given), assigned(dir.Path(), tt.redirected...)...); !slices.Equal(env, want) {
				t.Errorf("env = %q, want %q", env, want)
			}
		})
	}
}

func TestCheckTempStartsFromTheProcessEnvironmentWhenGivenNone(t *testing.T) {
	useCacheHome(t, t.TempDir())
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} {
		t.Setenv(name, "")
	}
	t.Setenv("ENDMIN_TEST_INHERITED", "1")
	env, dir, err := scratch.CheckTemp(nil)
	if err != nil {
		t.Fatal(err)
	}
	if dir == nil {
		t.Fatal("got no directory, want one because no variable names one")
	}
	closeDir(t, dir)
	if !slices.Contains(env, "ENDMIN_TEST_INHERITED=1") {
		t.Errorf("env = %q, want the variables of the process in it", env)
	}
}

func TestCheckTempReportsAMissingUserCache(t *testing.T) {
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData", "home"} {
		t.Setenv(name, "")
	}
	given := []string{"TMPDIR="}
	env, dir, err := scratch.CheckTemp(given)
	if err == nil {
		t.Error("err = nil, want the lookup of the user cache directory to fail")
	}
	if dir != nil {
		t.Errorf("made %s, want no directory", dir.Path())
	}
	if !slices.Equal(env, given) {
		t.Errorf("env = %q, want it unchanged as %q", env, given)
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
