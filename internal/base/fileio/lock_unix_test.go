//go:build unix

package fileio

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestLockSerializesWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	var counter atomic.Int64
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for range 100 {
				unlock, err := Lock(path)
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
	must.Equal(t, counter.Load(), 200)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode: %v %v", info, err)
	}
}

func TestUnlockReleasesLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	unlock, err := Lock(path)
	must.OK(t, err)
	must.OK(t, unlock())
	done := make(chan error, 1)
	go func() {
		unlock, err := Lock(path)
		if err != nil {
			done <- err
			return
		}
		done <- unlock()
	}()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		must.OK(t, err)
	case <-timer.C:
		t.Fatal("a second Lock blocked after unlock")
	}
	if _, err := Lock(filepath.Join(t.TempDir(), "missing", "state.lock")); err == nil {
		t.Fatal("Lock must fail when the parent directory is missing")
	}
}

func TestTryLockFailsWhenHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	unlock, err := TryLock(path)
	must.OK(t, err)
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("second TryLock = %v, want ErrLocked", err)
	}
	must.OK(t, unlock())
	unlock, err = TryLock(path)
	if err != nil {
		t.Fatalf("TryLock after unlock: %v", err)
	}
	must.OK(t, unlock())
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

	unlock, err := Lock(path)
	must.OK(t, err)
	if locked, err := IsLocked(path); err != nil || !locked {
		t.Fatalf("IsLocked(held) = %v, %v; want true, nil", locked, err)
	}
	must.OK(t, unlock())
	if locked, err := IsLocked(path); err != nil || locked {
		t.Fatalf("IsLocked(released) = %v, %v; want false, nil", locked, err)
	}

	release, err := TryLock(path)
	must.OK(t, err)
	if locked, err := IsLocked(path); err != nil || !locked {
		t.Fatalf("IsLocked(TryLock held) = %v, %v; want true, nil", locked, err)
	}
	must.OK(t, release())
	if locked, err := IsLocked(path); err != nil || locked {
		t.Fatalf("IsLocked(after TryLock release) = %v, %v; want false, nil", locked, err)
	}
}

func TestIsLockedConcurrentProbesDoNotContend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	unlock, err := Lock(path)
	must.OK(t, err)
	must.OK(t, unlock())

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
		{"Lock", Lock},
		{"TryLock", TryLock},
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
	release, err := Lock(path)
	must.OK(t, err)
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("TryLock while Lock held = %v, want ErrLocked", err)
	}
	must.OK(t, release())

	unlock, err := TryLock(path)
	must.OK(t, err)
	done := make(chan error, 1)
	go func() {
		release, err := Lock(path)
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
	must.OK(t, unlock())
	releaseTimer := time.NewTimer(30 * time.Second)
	defer releaseTimer.Stop()
	select {
	case err := <-done:
		must.OK(t, err)
	case <-releaseTimer.C:
		t.Fatal("Lock stayed blocked after the TryLock release")
	}
}
