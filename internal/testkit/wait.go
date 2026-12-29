package testkit

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
)

// hangAfter is the least time a wait gets: a deadline only tells a hang from a
// slow machine, so a passing test never spends it.
const hangAfter = 30 * time.Second

func WaitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.NewTimer(max(timeout, hangAfter))
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-ticker.C:
		}
	}
}

func WaitEvent[T any](t *testing.T, events <-chan T, timeout time.Duration, what string, label func(T) string, match func(T) bool) T {
	t.Helper()
	deadline := time.NewTimer(max(timeout, hangAfter))
	defer deadline.Stop()
	var seen []string
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatalf("event stream closed while waiting for %s; seen %v", what, seen)
			}
			seen = append(seen, label(event))
			if match(event) {
				return event
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s; seen %v", what, seen)
		}
	}
}

type Errors struct {
	mu     sync.Mutex
	errors []error
}

func (e *Errors) Add(err error) {
	if err == nil {
		return
	}
	e.mu.Lock()
	e.errors = append(e.errors, err)
	e.mu.Unlock()
}

func (e *Errors) First() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.errors) == 0 {
		return nil
	}
	return e.errors[0]
}

func OutsideTempDir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	if fspath.OutsideReadable(dir) {
		return dir
	}
	dir, err := os.MkdirTemp("/tmp", "endmin-outside-*")
	Must(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove outside temp directory %s: %v", dir, err)
		}
	})
	return dir
}

func Must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
