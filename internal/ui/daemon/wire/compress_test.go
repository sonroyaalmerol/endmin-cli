package wire

import (
	"net"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestACompressedLinkDeliversEachFlushAtOnce(t *testing.T) {
	a, b := net.Pipe()
	left, right := Compress(a), Compress(b)
	defer func() { _ = left.Close() }()
	defer func() { _ = right.Close() }()
	got := make(chan Frame, 3)
	go func() {
		dec := NewDecoder(right)
		for {
			var frame Frame
			if err := dec.Decode(&frame); err != nil {
				close(got)
				return
			}
			got <- frame
		}
	}()
	for i := uint64(1); i <= 3; i++ {
		data, err := Marshal(Frame{ID: i, Method: "ping"})
		must.OK(t, err)
		if _, err := left.Write(data); err != nil {
			t.Fatal(err)
		}
		must.OK(t, left.(Flusher).Flush())
		select {
		case frame := <-got:
			if frame.ID != i {
				t.Fatalf("frame %d came as %d", i, frame.ID)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("frame %d was held after its flush", i)
		}
	}
}
