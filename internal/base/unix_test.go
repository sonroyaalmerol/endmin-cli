//go:build unix

package base

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLockSerializesWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	var counter atomic.Int64
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for range 100 {
				unlock, err := LockFile(path)
				if err != nil {
					t.Errorf("Lock: %v", err)
					return
				}
				n := counter.Load()
				runtime.Gosched()
				counter.Store(n + 1)
				if err := unlock(); err != nil {
					t.Errorf("unlock: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	if got := counter.Load(); got != 200 {
		t.Fatalf("counter = %d, want 200", got)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode: %v %v", info, err)
	}
}

func TestUnlockReleasesLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	unlock, err := LockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		unlock, err := LockFile(path)
		if err != nil {
			done <- err
			return
		}
		done <- unlock()
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-timer.C:
		t.Fatal("a second Lock blocked after unlock")
	}
	if _, err := LockFile(filepath.Join(t.TempDir(), "missing", "state.lock")); err == nil {
		t.Fatal("Lock must fail when the parent directory is missing")
	}
}

func TestTryLockFailsWhenHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	unlock, err := TryLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLockFile(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("second TryLock = %v, want ErrLocked", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	unlock, err = TryLockFile(path)
	if err != nil {
		t.Fatalf("TryLock after unlock: %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
}

func TestIsLockedDoesNotCreateAndReportsState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.lock")

	locked, err := IsLocked(path)
	if err != nil || locked {
		t.Fatalf("IsLocked(missing) = %v, %v; want false, nil", locked, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("IsLocked created the lock file: stat = %v", err)
	}

	unlock, err := LockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if locked, err := IsLocked(path); err != nil || !locked {
		t.Fatalf("IsLocked(held) = %v, %v; want true, nil", locked, err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if locked, err := IsLocked(path); err != nil || locked {
		t.Fatalf("IsLocked(released) = %v, %v; want false, nil", locked, err)
	}

	release, err := TryLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if locked, err := IsLocked(path); err != nil || !locked {
		t.Fatalf("IsLocked(TryLock held) = %v, %v; want true, nil", locked, err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if locked, err := IsLocked(path); err != nil || locked {
		t.Fatalf("IsLocked(after TryLock release) = %v, %v; want false, nil", locked, err)
	}
}

func TestIsLockedConcurrentProbesDoNotContend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	unlock, err := LockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}

	const goroutines, iterations = 8, 100
	var wg sync.WaitGroup
	for range goroutines {
		wg.Go(func() {
			for range iterations {
				locked, err := IsLocked(path)
				if err != nil {
					t.Errorf("IsLocked on an unlocked file: %v", err)
					return
				}
				if locked {
					t.Error("IsLocked reported locked while only shared probes were held")
					return
				}
			}
		})
	}
	wg.Wait()

	for _, tc := range []struct {
		name string
		hold func(string) (func() error, error)
	}{
		{"Lock", LockFile},
		{"TryLock", TryLockFile},
	} {
		release, err := tc.hold(path)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		locked, err := IsLocked(path)
		if err != nil || !locked {
			t.Fatalf("IsLocked while %s held = %v, %v; want true, nil", tc.name, locked, err)
		}
		if err := release(); err != nil {
			t.Fatalf("%s release: %v", tc.name, err)
		}
	}
}

func TestTryLockAndLockAreMutuallyExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	release, err := LockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLockFile(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("TryLock while Lock held = %v, want ErrLocked", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}

	unlock, err := TryLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		release, err := LockFile(path)
		if err != nil {
			done <- err
			return
		}
		done <- release()
	}()
	heldTimer := time.NewTimer(50 * time.Millisecond)
	defer heldTimer.Stop()
	select {
	case err := <-done:
		t.Fatalf("Lock acquired while TryLock held: %v", err)
	case <-heldTimer.C:
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	releaseTimer := time.NewTimer(5 * time.Second)
	defer releaseTimer.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-releaseTimer.C:
		t.Fatal("Lock stayed blocked after the TryLock release")
	}
}
