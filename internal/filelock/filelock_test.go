//go:build unix

package filelock

import (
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
	unlock, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		unlock, err := Lock(path)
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
	if _, err := Lock(filepath.Join(t.TempDir(), "missing", "state.lock")); err == nil {
		t.Fatal("Lock must fail when the parent directory is missing")
	}
}
