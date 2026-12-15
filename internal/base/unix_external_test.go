//go:build unix

package base_test

import (
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func holdLock(t *testing.T, dir string) *os.File {
	t.Helper()
	lock, err := os.OpenFile(filepath.Join(dir, ".owner.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = lock.Close()
	})
	return lock
}

func TestSweepKeepsLockedDirWithDeadPID(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, fmt.Sprintf("%d-live", deadPID(t)))
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	holdLock(t, path)
	if err := base.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a locked dir was removed: %v", err)
	}
}

func TestSweepKeepsLockedPendingDir(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, fmt.Sprintf(".pending-%d-stale", deadPID(t)))
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	holdLock(t, path)
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := base.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a locked pending dir was removed: %v", err)
	}
}

func TestSweepKeepsFreshUnlockedPendingDir(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, fmt.Sprintf(".pending-%d-fresh", deadPID(t)))
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, ".owner.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := base.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a fresh unlocked pending dir was removed: %v", err)
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := base.SweepScratch(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a stale unlocked pending dir still exists: %v", err)
	}
}

func TestCloseReleasesOwnerLock(t *testing.T) {
	parent := t.TempDir()
	dir, err := base.NewScratchDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	path := dir.Path()
	lock, err := os.OpenFile(filepath.Join(path, ".owner.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = lock.Close()
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("a live dir lock was acquirable: %v", err)
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratch dir still exists: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the owner lock was not released: %v", err)
	}
}
