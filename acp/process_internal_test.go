package acp

import "testing"

func TestRingBufferKeepsTail(t *testing.T) {
	ring := newRingBuffer(8)
	ring.Write([]byte("abcdef"))
	ring.Write([]byte("ghij"))
	if ring.String() != "cdefghij" {
		t.Fatalf("ring = %q", ring.String())
	}
}
