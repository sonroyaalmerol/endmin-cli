//go:build unix

package scratch_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
)

func holdLock(t *testing.T, dir string) *os.File {
	t.Helper()
	lock, err := os.OpenFile(filepath.Join(dir, ".owner.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	must.OK(t, err)
	must.OK(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	t.Cleanup(func() {
		_ = lock.Close()
	})
	return lock
}

func TestSweepKeepsLockedDirWithDeadPID(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, fmt.Sprintf("%d-live", deadPID(t)))
	must.OK(t, os.Mkdir(path, 0o700))
	holdLock(t, path)
	must.OK(t, scratch.Sweep(parent))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a locked dir was removed: %v", err)
	}
}

func TestSweepKeepsLockedPendingDir(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, fmt.Sprintf(".pending-%d-stale", deadPID(t)))
	must.OK(t, os.Mkdir(path, 0o700))
	holdLock(t, path)
	old := time.Now().Add(-2 * time.Minute)
	must.OK(t, os.Chtimes(path, old, old))
	must.OK(t, scratch.Sweep(parent))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a locked pending dir was removed: %v", err)
	}
}

func TestSweepKeepsFreshUnlockedPendingDir(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, fmt.Sprintf(".pending-%d-fresh", deadPID(t)))
	must.OK(t, os.Mkdir(path, 0o700))
	must.OK(t, os.WriteFile(filepath.Join(path, ".owner.lock"), nil, 0o600))
	must.OK(t, scratch.Sweep(parent))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a fresh unlocked pending dir was removed: %v", err)
	}
	old := time.Now().Add(-2 * time.Minute)
	must.OK(t, os.Chtimes(path, old, old))
	must.OK(t, scratch.Sweep(parent))
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a stale unlocked pending dir still exists: %v", err)
	}
}

func TestCloseReleasesOwnerLock(t *testing.T) {
	parent := t.TempDir()
	dir, err := scratch.New(parent)
	must.OK(t, err)
	path := dir.Path()
	lock, err := os.OpenFile(filepath.Join(path, ".owner.lock"), os.O_RDWR, 0)
	must.OK(t, err)
	defer func() {
		_ = lock.Close()
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("a live dir lock was acquirable: %v", err)
	}
	must.OK(t, dir.Close())
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratch dir still exists: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the owner lock was not released: %v", err)
	}
}
