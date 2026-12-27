package core

import (
	"errors"
	"os"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
)

// Windows cannot remove a file that is open, and a daemon that restarts in
// place would keep one more of them each time.
func TestARunClosedWhileItBeginsHoldsNoLog(t *testing.T) {
	dir := t.TempDir()
	c, err := New(WithAgentDir(dir), WithHome(t.TempDir()), WithRunStore())
	if err != nil {
		t.Fatal(err)
	}
	r := &Run{id: "0123456789abcdef", core: c, bus: pubsub.New[Event](0)}
	if err := r.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := r.keep(); !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v, want ErrClosed", err)
	}
	select {
	case <-r.history.CurrentLog().Stopped():
	default:
		t.Fatal("a closed run keeps its log open")
	}
	if _, err := runs.ReadMeta(dir, r.id); err != nil {
		t.Fatalf("where the run stood was not kept: %v", err)
	}
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCoreCloseWaitsForConcurrentRunKeep(t *testing.T) {
	for range 20 {
		dir := t.TempDir()
		c, err := New(WithAgentDir(dir), WithHome(t.TempDir()), WithRunStore())
		if err != nil {
			t.Fatal(err)
		}
		r := &Run{id: "0123456789abcdef", core: c, bus: pubsub.New[Event](0)}
		c.mu.Lock()
		c.runs[r.id] = r
		c.order = append(c.order, r.id)
		c.starting.Add(1)
		c.mu.Unlock()
		sub := r.bus.Subscribe()
		release := make(chan struct{})
		kept := make(chan error, 1)
		go func() {
			defer c.starting.Done()
			<-release
			kept <- r.keep()
		}()
		closed := make(chan error, 1)
		go func() { closed <- c.Close(t.Context()) }()
		if _, ok := <-sub.Events(); ok {
			t.Fatal("the run's bus closed with an event still queued")
		}
		close(release)
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-kept:
			if !errors.Is(err, ErrClosed) {
				t.Fatalf("keep err = %v, want ErrClosed", err)
			}
		default:
			t.Fatal("Close returned before the run's keep finished")
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("the closed run still holds its log: %v", err)
		}
	}
}
