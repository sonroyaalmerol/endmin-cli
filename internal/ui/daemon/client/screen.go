package client

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// Screen is a screen of the daemon, which a frontend draws from the patches
// it takes.
type Screen struct {
	c     *Client
	begin view.Begin

	mu      sync.Mutex
	seq     uint64
	patches []view.Patch
	wake    chan struct{}
	// next is the number of the next event, and sent those the daemon did
	// not say it took, to send again after the link dropped.
	next uint64
	sent []wire.EventParams
}

// Screen opens a screen. The daemon makes it; Patches brings it.
func (c *Client) Screen(begin view.Begin) *Screen {
	if begin.ID == "" {
		begin.ID = rand.Text()
	}
	s := &Screen{c: c, begin: begin, wake: make(chan struct{}, 1)}
	c.mu.Lock()
	c.screens[begin.ID] = s
	c.mu.Unlock()
	s.again()
	return s
}

// again opens the screen from the last patch there is, and sends what the
// daemon may not have.
func (s *Screen) again() {
	s.mu.Lock()
	open := wire.OpenParams{Begin: s.begin, Since: s.seq}
	sent := append([]wire.EventParams(nil), s.sent...)
	s.mu.Unlock()
	s.c.tell(wire.ScreenOpen, open)
	for _, event := range sent {
		s.send(event)
	}
}

func (s *Screen) changed(changes wire.Changes) {
	s.mu.Lock()
	if changes.Seq > s.seq || len(changes.Patches) > 0 {
		s.seq = changes.Seq
	}
	s.begin.Run = changes.Run
	// The decoder hands us a fresh slice on each push.
	if len(s.patches) == 0 {
		s.patches = changes.Patches
	} else {
		s.patches = append(s.patches, changes.Patches...)
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Wake says that there are patches to take.
func (s *Screen) Wake() <-chan struct{} { return s.wake }

// Patches takes what changed since it was last called.
func (s *Screen) Patches() []view.Patch {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.patches
	s.patches = nil
	return out
}

// Do tells the daemon what the user did. It does not wait, also while there
// is no link: what was done meanwhile arrives once there is one.
func (s *Screen) Do(event view.Event) {
	s.mu.Lock()
	s.next++
	params := wire.EventParams{Screen: s.begin.ID, N: s.next, Event: event}
	s.sent = append(s.sent, params)
	s.mu.Unlock()
	s.c.mu.Lock()
	linked := s.c.link != nil
	s.c.mu.Unlock()
	if linked {
		s.send(params)
	}
}

func (s *Screen) send(params wire.EventParams) {
	n := params.N
	_, err := s.c.send(s.c.ctx, wire.ScreenEvent, params, func(f wire.Frame) {
		if f.Error != nil {
			return // it goes again with the next link
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for len(s.sent) > 0 && s.sent[0].N <= n {
			s.sent[0] = wire.EventParams{} // Drop references to acknowledged attachments.
			s.sent = s.sent[1:]
		}
		if len(s.sent) == 0 {
			s.sent = nil
		}
	})
	if err != nil && !errors.Is(err, ErrClosed) {
		s.c.log.Debug("daemon client: send an event", "error", err)
	}
}

// Close ends the screen for good. The run on it goes on.
func (s *Screen) Close() {
	s.c.mu.Lock()
	delete(s.c.screens, s.begin.ID)
	s.c.mu.Unlock()
	s.c.tell(wire.ScreenClose, wire.ScreenParams{Screen: s.begin.ID})
}

// CatchReturn waits for a page that ends by sending the browser back to an
// address of the machine it runs on, such as a sign-in does: the daemon, who
// listens there, is on another one. What came back is sent with do.
func (s *Screen) CatchReturn(page, do string) {
	if s.c.Local() {
		return
	}
	back, err := auth.ListenFor(s.c.ctx, page, "your account")
	if err != nil {
		return // this page does not come back
	}
	s.c.wg.Go(func() {
		if came, err := back.Wait(s.c.ctx); err == nil {
			s.Do(view.Event{Do: do, Value: came})
		}
	})
}

// RPC has the daemon speak JSON-RPC with whoever is on in and out, until
// either ends.
func (c *Client) RPC(ctx context.Context, in io.Reader, out io.Writer, model string) error {
	over := make(chan struct{})
	c.mu.Lock()
	c.rpc, c.rpcOver = out, over
	l := c.link
	c.mu.Unlock()
	if l == nil {
		return ErrDisconnected
	}
	if err := c.Call(ctx, wire.RPCOpen, wire.RPCParams{Model: model}, nil); err != nil {
		return err
	}
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := in.Read(buf)
			if n > 0 {
				// tell encodes the data before returning, so the next read can reuse buf.
				c.tell(wire.RPCWrite, wire.RPCParams{Data: buf[:n]})
			}
			if err != nil {
				c.tell(wire.RPCClose, wire.RPCParams{})
				return
			}
		}
	}()
	select {
	case <-over:
		return nil
	case <-l.done:
		return ErrDisconnected
	case <-ctx.Done():
		return nil
	}
}

func (c *Client) rpcSaid(data []byte) {
	c.mu.Lock()
	out, over := c.rpc, c.rpcOver
	if len(data) == 0 {
		c.rpcOver = nil
	}
	c.mu.Unlock()
	if len(data) == 0 {
		if over != nil {
			close(over)
		}
		return
	}
	if out == nil {
		return
	}
	if _, err := out.Write(data); err != nil {
		c.log.Debug("daemon client: write json-rpc", "error", err)
	}
}
