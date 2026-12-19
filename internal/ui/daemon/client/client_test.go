package client

import (
	"context"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
	"testing"
)

func BenchmarkReceivePatches(b *testing.B) {
	s := &Screen{wake: make(chan struct{}, 1)}
	changes := wire.Changes{Seq: 1, Patches: make([]view.Patch, 64)}
	for b.Loop() {
		s.changed(changes)
		s.Patches()
	}
}
func BenchmarkQueueRPC(b *testing.B) {
	l := &link{out: make(chan []byte, 1), done: make(chan struct{})}
	c := &Client{ctx: context.Background(), link: l}
	buf := make([]byte, 64<<10)
	for b.Loop() {
		c.tell(wire.RPCWrite, wire.RPCParams{Data: buf})
		<-l.out
	}
}

func TestAcknowledgedEventReleasesAttachments(t *testing.T) {
	c := &Client{ctx: context.Background(), pending: map[uint64]func(wire.Frame){}, link: &link{out: make(chan []byte, 2), done: make(chan struct{})}}
	s := &Screen{c: c}
	s.Do(view.Event{Files: []view.File{{Data: []byte("file")}}})
	s.Do(view.Event{Value: "next"})
	sent := s.sent
	c.pending[1](wire.Frame{})
	if sent[0].Event.Files != nil || len(s.sent) != 1 || s.sent[0].Event.Value != "next" {
		t.Fatal("wrong events retained")
	}
	c.pending[2](wire.Frame{})
	if s.sent != nil {
		t.Fatal("drained queue retained")
	}
}
