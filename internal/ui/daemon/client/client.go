// Package client is a frontend's side of the daemon protocol: it keeps the
// link up, and opens the screens again where they were when it drops.
package client

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
)

var (
	// ErrDisconnected answers a request the link dropped before its answer.
	ErrDisconnected = wire.ErrDisconnected
	ErrClosed       = errors.New("the client is closed")
)

type Options struct {
	// Dial opens a link to the daemon.
	Dial func(ctx context.Context) (net.Conn, error)
	// Name says what the frontend is, such as "tui".
	Name string
	// Compress compresses the link, as a daemon on another machine expects.
	Compress bool
	Logger   *slog.Logger
}

const (
	pingEvery    = 15 * time.Second
	pingTimeout  = 30 * time.Second
	backoffStart = 100 * time.Millisecond
	maxBackoff   = 5 * time.Second
	outQueue     = 256
)

type Client struct {
	opts   Options
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	link    *link
	up      chan struct{}
	nextID  uint64
	pending map[uint64]func(wire.Frame)
	hello   wire.HelloResult
	screens map[string]*Screen
	rpc     io.Writer
	rpcOver chan struct{}
	rtt     time.Duration
}

type link struct {
	nc   net.Conn
	out  chan *bytes.Buffer
	done chan struct{}
	once sync.Once
	log  *slog.Logger
}

func (l *link) close() {
	l.once.Do(func() {
		close(l.done)
		if err := base.IgnoreClosed(l.nc.Close()); err != nil {
			l.log.Debug("daemon client: close the link", "error", err)
		}
	})
}

// Dial links to the daemon and keeps the link up until Close; ctx bounds
// only the first link.
func Dial(ctx context.Context, opts Options) (*Client, error) {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Name == "" {
		opts.Name = "frontend"
	}
	cctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c := &Client{
		opts:    opts,
		log:     opts.Logger,
		ctx:     cctx,
		cancel:  cancel,
		up:      make(chan struct{}),
		pending: map[uint64]func(wire.Frame){},
		screens: map[string]*Screen{},
	}
	l, err := c.connect(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	c.wg.Go(func() { c.keep(l) })
	return c, nil
}

// Close ends the link; the runs go on in the daemon.
func (c *Client) Close() error {
	// keep closes the link once canceled.
	c.mu.Lock()
	l := c.link
	c.mu.Unlock()
	if l != nil {
		c.flush(l)
	}
	c.cancel()
	c.wg.Wait()
	return nil
}

// flush waits, a moment at most, until the daemon has what was sent: it
// reads in order, so the answer to a ping says it read all before it.
func (c *Client) flush(l *link) {
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Second)
	defer cancel()
	arrived := make(chan wire.Frame, 1)
	if _, err := c.sendOn(l, wire.Ping, nil, answer(arrived)); err != nil {
		return
	}
	select {
	case <-arrived:
	case <-l.done:
	case <-ctx.Done():
	}
}

// Local says the daemon runs on this machine, so files can go by path.
func (c *Client) Local() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hello.Local
}

func (c *Client) Hello() wire.HelloResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hello
}

// RTT is how long the last ping took to come back.
func (c *Client) RTT() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rtt
}

// connect opens a link and says hello on it.
func (c *Client) connect(ctx context.Context) (*link, error) {
	nc, err := c.opts.Dial(ctx)
	if err != nil {
		return nil, err
	}
	if c.opts.Compress {
		nc = wire.Compress(nc)
	}
	l := &link{nc: nc, out: make(chan *bytes.Buffer, outQueue), done: make(chan struct{}), log: c.log}
	c.wg.Go(func() { c.write(l) })
	c.wg.Go(func() { c.read(l) })
	reply := make(chan wire.Frame, 1)
	if _, err := c.sendOn(l, wire.Hello, wire.HelloParams{Version: wire.Version, Client: c.opts.Name, SSH: os.Getenv("SSH_CONNECTION")}, answer(reply)); err != nil {
		l.close()
		return nil, err
	}
	var hello wire.HelloResult
	select {
	case frame := <-reply:
		if err := result(frame, &hello); err != nil {
			l.close()
			return nil, err
		}
	case <-l.done:
		return nil, ErrDisconnected
	case <-ctx.Done():
		l.close()
		return nil, ctx.Err()
	}
	c.mu.Lock()
	c.hello = hello
	c.link = l
	close(c.up)
	c.mu.Unlock()
	return l, nil
}

// keep watches the link and, when it drops, links again and opens every
// screen where it was.
func (c *Client) keep(l *link) {
	failures := 0
	for {
		c.ping(l)
		l.close()
		c.mu.Lock()
		if c.link == l {
			c.link = nil
			c.up = make(chan struct{})
		}
		c.mu.Unlock()
		c.failPending()
		if c.ctx.Err() != nil {
			return
		}
		for {
			next, err := c.connect(c.ctx)
			if err == nil {
				l = next
				failures = 0
				break
			}
			if c.ctx.Err() != nil {
				return
			}
			c.log.Debug("daemon client: link again", "error", err)
			select {
			case <-time.After(base.Backoff(backoffStart, maxBackoff, failures)):
			case <-c.ctx.Done():
				return
			}
			failures++
		}
		c.mu.Lock()
		screens := make([]*Screen, 0, len(c.screens))
		for _, s := range c.screens {
			screens = append(screens, s)
		}
		c.mu.Unlock()
		for _, s := range screens {
			s.again()
		}
	}
}

// ping checks the link until it drops.
func (c *Client) ping(l *link) {
	ticker := time.NewTicker(pingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-c.ctx.Done():
			return
		case <-ticker.C:
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(c.ctx, pingTimeout)
		err := c.Call(ctx, wire.Ping, nil, nil)
		cancel()
		if err != nil {
			l.close()
			return
		}
		c.mu.Lock()
		c.rtt = time.Since(start)
		c.mu.Unlock()
	}
}

func (c *Client) failPending() {
	c.mu.Lock()
	pending := c.pending
	c.pending = map[uint64]func(wire.Frame){}
	c.mu.Unlock()
	for _, reply := range pending {
		reply(wire.Frame{Error: wire.Fail(ErrDisconnected)})
	}
}

func (c *Client) write(l *link) {
	w := bufio.NewWriterSize(l.nc, 64<<10)
	for {
		select {
		case frame := <-l.out:
			_, err := w.Write(frame.Bytes())
			base.Buffers.Put(frame)
			if err != nil {
				l.close()
				return
			}
			if len(l.out) > 0 {
				continue
			}
			if err := w.Flush(); err != nil {
				l.close()
				return
			}
			if f, ok := l.nc.(wire.Flusher); ok {
				if err := f.Flush(); err != nil {
					l.close()
					return
				}
			}
		case <-l.done:
			return
		}
	}
}

func (c *Client) read(l *link) {
	defer l.close()
	dec := wire.NewDecoder(bufio.NewReaderSize(l.nc, 64<<10))
	for {
		var frame wire.Frame
		if err := dec.Decode(&frame); err != nil {
			return
		}
		if frame.Push != "" {
			c.pushed(frame)
			continue
		}
		c.mu.Lock()
		reply := c.pending[frame.ID]
		delete(c.pending, frame.ID)
		c.mu.Unlock()
		if reply != nil {
			reply(frame)
		}
	}
}

// send queues a request; reply, when set, gets its answer. It waits for a
// link while there is none.
func (c *Client) send(ctx context.Context, method string, params any, reply func(wire.Frame)) (uint64, error) {
	for {
		c.mu.Lock()
		l, up := c.link, c.up
		c.mu.Unlock()
		if l != nil {
			return c.sendOn(l, method, params, reply)
		}
		select {
		case <-up:
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-c.ctx.Done():
			return 0, ErrClosed
		}
	}
}

// sendOn queues a request on l and returns its id, which is zero when
// nobody waits for the answer.
func (c *Client) sendOn(l *link, method string, params any, reply func(wire.Frame)) (uint64, error) {
	frame := wire.ValueFrame{Method: method, Params: params}
	if reply != nil {
		c.mu.Lock()
		c.nextID++
		frame.ID = c.nextID
		c.pending[frame.ID] = reply
		c.mu.Unlock()
	}
	data, err := wire.EncodeFrame(frame)
	if err != nil {
		if reply != nil {
			c.mu.Lock()
			delete(c.pending, frame.ID)
			c.mu.Unlock()
		}
		return 0, err
	}
	select {
	case l.out <- data:
		return frame.ID, nil
	case <-l.done:
		base.Buffers.Put(data)
		if reply != nil {
			c.mu.Lock()
			delete(c.pending, frame.ID)
			c.mu.Unlock()
		}
		return 0, ErrDisconnected
	}
}

// Call asks the daemon and waits for the answer, which goes in out. When ctx
// ends first, the daemon is told to stop.
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	reply := make(chan wire.Frame, 1)
	id, err := c.send(ctx, method, params, answer(reply))
	if err != nil {
		return err
	}
	select {
	case frame := <-reply:
		return result(frame, out)
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		c.tell(wire.Cancel, wire.CancelParams{ID: id})
		return ctx.Err()
	}
}

// tell asks the daemon without waiting for the answer.
func (c *Client) tell(method string, params any) {
	if _, err := c.send(c.ctx, method, params, nil); err != nil {
		c.log.Debug("daemon client: send", "method", method, "error", err)
	}
}

// answer hands the one answer to a request to reply, which has room for it.
func answer(reply chan<- wire.Frame) func(wire.Frame) {
	return func(f wire.Frame) {
		select {
		case reply <- f:
		default:
		}
	}
}

func result(frame wire.Frame, out any) error {
	if frame.Error != nil {
		return frame.Error
	}
	if out == nil || len(frame.Result) == 0 {
		return nil
	}
	return wire.Unmarshal(frame.Result, out)
}

func (c *Client) pushed(frame wire.Frame) {
	switch frame.Push {
	case wire.PushScreen:
		c.mu.Lock()
		s := c.screens[frame.Key]
		c.mu.Unlock()
		var changes wire.Changes
		if err := wire.Unmarshal(frame.Data, &changes); err != nil {
			c.log.Warn("daemon client: read a screen", "error", err)
			return
		}
		if s != nil {
			s.changed(changes)
		}
	case wire.PushRPC:
		var data []byte
		if err := wire.Unmarshal(frame.Data, &data); err != nil {
			c.log.Warn("daemon client: read json-rpc", "error", err)
			return
		}
		c.rpcSaid(data)
	}
}

// GitCredential signs git in to a host, asking the user when needed.
func (c *Client) GitCredential(ctx context.Context, host, repository string) (wire.GitCredential, error) {
	var out wire.GitCredential
	err := c.Call(ctx, wire.GitSignIn, wire.GitCredential{Host: host, Repository: repository}, &out)
	return out, err
}
