package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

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
	if _, err := os.Stat(filepath.Join(dir, "runs", r.id, "meta.cbor")); err != nil {
		t.Fatalf("where the run stood was not kept: %v", err)
	}
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
