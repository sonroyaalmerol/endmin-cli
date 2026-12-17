// Package client is a frontend's side of the daemon protocol. It keeps a
// copy of everything the frontend shows, kept current by the daemon's
// pushes, so the frontend reads without waiting on the link; and it keeps
// the link up, attaching again where it left off when the link drops.
package client

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui"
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
	pingEvery   = 15 * time.Second
	pingTimeout = 30 * time.Second
	maxBackoff  = 5 * time.Second
	outQueue    = 256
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
	runs    map[string]*Run
	mirrors map[string]*mirror
	rtt     time.Duration

	notices chan tui.Notice
	// setupMoved wakes whoever draws the setup.
	setupMoved chan struct{}
}

type link struct {
	nc   net.Conn
	out  chan []byte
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
		opts:       opts,
		log:        opts.Logger,
		ctx:        cctx,
		cancel:     cancel,
		up:         make(chan struct{}),
		pending:    map[uint64]func(wire.Frame){},
		runs:       map[string]*Run{},
		mirrors:    map[string]*mirror{},
		notices:    make(chan tui.Notice, 64),
		setupMoved: make(chan struct{}, 1),
	}
	l, err := c.connect(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	c.wg.Go(func() { c.keep(l) })
	return c, nil
}

// Close ends the link and the streams of every run; the runs go on in the
// daemon.
func (c *Client) Close() error {
	c.mu.Lock()
	runs := make([]*Run, 0, len(c.runs))
	for _, r := range c.runs {
		runs = append(runs, r)
	}
	c.mu.Unlock()
	for _, r := range runs {
		r.drop()
	}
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

// Notices are what failed after nobody waited for it any more.
func (c *Client) Notices() <-chan tui.Notice { return c.notices }

func (c *Client) notice(level, message string) {
	select {
	case c.notices <- tui.Notice{Level: level, Text: message}:
	default:
		c.log.Warn("daemon client: notice dropped", "message", message)
	}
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
	l := &link{nc: nc, out: make(chan []byte, outQueue), done: make(chan struct{}), log: c.log}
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

// keep watches the link and, when it drops, links again and picks up every
// topic and run where it was.
func (c *Client) keep(l *link) {
	backoff := 100 * time.Millisecond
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
				backoff = 100 * time.Millisecond
				break
			}
			if c.ctx.Err() != nil {
				return
			}
			c.log.Debug("daemon client: link again", "error", err)
			select {
			case <-time.After(backoff):
			case <-c.ctx.Done():
				return
			}
			backoff = min(backoff*2, maxBackoff)
		}
		c.wg.Go(c.restore)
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

// restore subscribes again to every topic and attaches again to every run,
// each from where it was.
func (c *Client) restore() {
	c.mu.Lock()
	mirrors := make([]*mirror, 0, len(c.mirrors))
	for _, m := range c.mirrors {
		mirrors = append(mirrors, m)
	}
	runs := make([]*Run, 0, len(c.runs))
	for _, r := range c.runs {
		runs = append(runs, r)
	}
	c.mu.Unlock()
	for _, m := range mirrors {
		if err := c.subscribe(c.ctx, m); err != nil {
			c.log.Debug("daemon client: subscribe again", "topic", m.params.Topic, "error", err)
		}
	}
	for _, r := range runs {
		r.reattach(c.ctx)
	}
}

func (c *Client) write(l *link) {
	w := bufio.NewWriterSize(l.nc, 64<<10)
	for {
		select {
		case frame := <-l.out:
			if _, err := w.Write(frame); err != nil {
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
	frame := wire.Frame{Method: method}
	if params != nil {
		data, err := wire.Marshal(params)
		if err != nil {
			return 0, err
		}
		frame.Params = data
	}
	if reply != nil {
		c.mu.Lock()
		c.nextID++
		frame.ID = c.nextID
		c.pending[frame.ID] = reply
		c.mu.Unlock()
	}
	data, err := wire.Marshal(frame)
	if err != nil {
		return 0, err
	}
	select {
	case l.out <- data:
		return frame.ID, nil
	case <-l.done:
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
		c.Go(wire.Cancel, wire.CancelParams{ID: id}, func(error) {})
		return ctx.Err()
	}
}

// Go asks the daemon without waiting. A failure becomes a notice, or goes to
// failed when that is set.
func (c *Client) Go(method string, params any, failed func(error)) {
	if failed == nil {
		failed = func(err error) { c.notice("error", err.Error()) }
	}
	_, err := c.send(c.ctx, method, params, func(f wire.Frame) {
		if f.Error != nil {
			failed(f.Error)
		}
	})
	if err != nil && !errors.Is(err, ErrClosed) {
		failed(err)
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
	case wire.PushEvents:
		var events []wire.Event
		if err := wire.Unmarshal(frame.Data, &events); err != nil {
			c.log.Warn("daemon client: read events", "error", err)
			return
		}
		if r := c.run(frame.Key); r != nil {
			r.deliver(events)
		}
	case wire.PushRun:
		var state wire.RunState
		if err := wire.Unmarshal(frame.Data, &state); err != nil {
			c.log.Warn("daemon client: read a run state", "error", err)
			return
		}
		if r := c.run(frame.Key); r != nil {
			r.setState(state)
		}
	case wire.PushNotice:
		var notice wire.Notice
		if wire.Unmarshal(frame.Data, &notice) == nil {
			c.notice(notice.Level, notice.Message)
		}
	case wire.PushRuns, wire.PushConfig, wire.PushSessions, wire.PushWorkspace, wire.PushSetup:
		c.mu.Lock()
		m := c.mirrors[mirrorKey(topicOf(frame.Push), frame.Key)]
		c.mu.Unlock()
		if m != nil {
			m.set(frame.Data)
		}
	}
}

func topicOf(push string) string {
	switch push {
	case wire.PushRuns:
		return wire.TopicRuns
	case wire.PushConfig:
		return wire.TopicConfig
	case wire.PushSessions:
		return wire.TopicSessions
	case wire.PushSetup:
		return wire.TopicSetup
	}
	return wire.TopicWorkspace
}

func (c *Client) run(id string) *Run {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs[id]
}
