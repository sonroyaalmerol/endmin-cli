// Package daemon serves the runs of one Core to every frontend attached to
// it, terminal or browser, on this machine or another, so they all see the
// same runs. See package wire for the protocol.
package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/setup"
	"github.com/sonroyaalmerol/endmin-cli/internal/setup/steps"
)

type Options struct {
	Core     *core.Core
	Settings *settings.Store
	Config   *settings.ConfigService
	Sessions *settings.SessionStore
	AgentDir string
	Home     string
	Logger   *slog.Logger
	// Poll is how often a topic is looked at for changes; zero is a second.
	Poll time.Duration
	// Viewers is told who watches each run, and Previews what ended; nil
	// serves none.
	Viewers  *preview.Viewers
	Previews *preview.Service
	// Setup takes the user through what is missing, and Git signs git in.
	Setup *setup.Engine
	Git   *steps.Credentials
	// Tailnet tells where the daemon is on the tailnet; nil when it is not to be.
	Tailnet func() *wire.Tailnet
	// Stop ends the daemon when a frontend asks it to; nil refuses.
	Stop func()
	// Build is the daemon's release, told to frontends.
	Build string
	// ReapEvery is how often idle runs are looked for; zero is a minute.
	ReapEvery time.Duration
}

type Server struct {
	opts    Options
	log     *slog.Logger
	hub     *hub
	wg      sync.WaitGroup
	watched sync.Once

	attachMu sync.Mutex
	attached map[string]int
}

func New(opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Poll <= 0 {
		opts.Poll = time.Second
	}
	if opts.ReapEvery <= 0 {
		opts.ReapEvery = time.Minute
	}
	s := &Server{opts: opts, log: opts.Logger, attached: map[string]int{}}
	s.hub = newHub(s)
	return s
}

// Serve answers every connection ln accepts until ctx ends. local says the
// connections come from this machine.
func (s *Server) Serve(ctx context.Context, ln net.Listener, local bool) error {
	return s.serve(ctx, ln, func(nc net.Conn) { s.ServeConn(ctx, nc, local) })
}

// ServeRemote answers the connections of frontends on other machines, which
// are compressed (see wire.Compress).
func (s *Server) ServeRemote(ctx context.Context, ln net.Listener) error {
	return s.serve(ctx, ln, func(nc net.Conn) { s.ServeConn(ctx, wire.Compress(nc), false) })
}

func (s *Server) serve(ctx context.Context, ln net.Listener, answer func(net.Conn)) error {
	stop := context.AfterFunc(ctx, func() {
		if err := base.IgnoreClosed(ln.Close()); err != nil {
			s.log.Warn("daemon: close the listener", "error", err)
		}
	})
	defer stop()
	s.start(ctx)
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var temporary interface{ Temporary() bool }
			if errors.As(err, &temporary) && temporary.Temporary() {
				select {
				case <-time.After(50 * time.Millisecond):
				case <-ctx.Done():
					return nil
				}
				continue
			}
			return err
		}
		s.wg.Go(func() { answer(nc) })
	}
}

// Wait returns once every connection ended.
func (s *Server) Wait() {
	s.wg.Wait()
	s.hub.wait()
}

const (
	// idleLimit ends a connection that sent nothing for this long; frontends
	// ping well within it.
	idleLimit = 90 * time.Second
	// outQueue is how many frames wait for a slow link before the pushes of
	// a run wait too, and then join what they carry.
	outQueue = 64
)

// start runs, once and until ctx ends, what watches the runs for every
// connection.
func (s *Server) start(ctx context.Context) {
	s.watched.Do(func() {
		s.wg.Go(func() { s.watchRuns(ctx) })
		s.wg.Go(func() { s.reap(ctx) })
	})
}

// ServeConn speaks the protocol on nc until either side ends it.
func (s *Server) ServeConn(ctx context.Context, nc net.Conn, local bool) {
	s.start(ctx)
	serving := ctx
	ctx, cancel := context.WithCancel(ctx)
	c := &conn{
		s:        s,
		nc:       nc,
		viewer:   preview.Viewer{Kind: preview.Tailnet},
		local:    local,
		ctx:      ctx,
		cancel:   cancel,
		out:      make(chan []byte, outQueue),
		inflight: map[uint64]context.CancelFunc{},
		runs:     map[string]*attachment{},
		journals: map[uint64]*settings.SessionJournal{},
		logins:   map[string]settings.OAuthLogin{},
		choices:  map[string][]settings.AccountChoice{},
		ordered:  make(chan wire.Frame, outQueue),
	}
	var wg sync.WaitGroup
	wg.Go(c.write)
	ordered := make(chan struct{})
	wg.Go(func() {
		defer close(ordered)
		c.inOrder(serving)
	})
	stop := context.AfterFunc(ctx, func() {
		c.deadlineMu.Lock()
		defer c.deadlineMu.Unlock()
		if err := nc.SetReadDeadline(time.Now()); err != nil {
			s.log.Debug("daemon: end a connection", "error", err)
		}
	})
	defer stop()
	err := c.read()
	// What the frontend asked for before it left is still done.
	close(c.ordered)
	select {
	case <-ordered:
	case <-serving.Done():
	}
	cancel()
	if closeErr := base.IgnoreClosed(nc.Close()); closeErr != nil {
		s.log.Debug("daemon: close a connection", "error", closeErr)
	}
	wg.Wait()
	c.wg.Wait()
	c.cleanup()
	if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		s.log.Debug("daemon: connection ended", "error", err)
	}
}

type conn struct {
	s      *Server
	nc     net.Conn
	local  bool
	ctx    context.Context
	cancel context.CancelFunc
	out    chan []byte
	// ordered are the requests that must happen in the order they came,
	// such as two messages to one run.
	ordered chan wire.Frame
	wg      sync.WaitGroup

	deadlineMu sync.Mutex
	// viewer is where the frontend's user is.
	viewer preview.Viewer

	mu          sync.Mutex
	hello       bool
	inflight    map[uint64]context.CancelFunc
	runs        map[string]*attachment
	topics      []*topic
	journals    map[uint64]*settings.SessionJournal
	nextJournal uint64
	logins      map[string]settings.OAuthLogin
	choices     map[string][]settings.AccountChoice
}

func (c *conn) read() error {
	dec := wire.NewDecoder(bufio.NewReaderSize(c.nc, 64<<10))
	for {
		if err := c.extendDeadline(); err != nil {
			return err
		}
		var frame wire.Frame
		if err := dec.Decode(&frame); err != nil {
			return err
		}
		if !c.hello && frame.Method != wire.Hello && frame.Method != wire.Stop {
			c.reply(frame, nil, errors.New("say hello first"))
			continue
		}
		c.dispatch(frame)
	}
}

// extendDeadline gives the link idleLimit to send its next frame, unless
// the connection is ending: its end sets the deadline it must not undo.
func (c *conn) extendDeadline() error {
	c.deadlineMu.Lock()
	defer c.deadlineMu.Unlock()
	if err := c.ctx.Err(); err != nil {
		return err
	}
	return c.nc.SetReadDeadline(time.Now().Add(idleLimit))
}

// write sends what is queued, as many frames at once as are waiting.
func (c *conn) write() {
	w := bufio.NewWriterSize(c.nc, 64<<10)
	for {
		select {
		case line := <-c.out:
			if _, err := w.Write(line); err != nil {
				c.cancel()
				return
			}
			if len(c.out) > 0 {
				continue
			}
			if err := flush(w, c.nc); err != nil {
				c.cancel()
				return
			}
		case <-c.ctx.Done():
			c.drainOut(w)
			return
		}
	}
}

// drainOut sends what is still queued when the connection ends, such as the
// answer to the request that stopped the daemon.
func (c *conn) drainOut(w *bufio.Writer) {
	if err := c.nc.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return
	}
	for {
		select {
		case line := <-c.out:
			if _, err := w.Write(line); err != nil {
				return
			}
		default:
			if err := flush(w, c.nc); err != nil {
				c.s.log.Debug("daemon: send the last answers", "error", err)
			}
			return
		}
	}
}

// flush sends what w holds, and what the link holds after it.
func flush(w *bufio.Writer, nc net.Conn) error {
	if err := w.Flush(); err != nil {
		return err
	}
	if f, ok := nc.(wire.Flusher); ok {
		return f.Flush()
	}
	return nil
}

func (c *conn) send(frame wire.Frame) bool {
	line, err := wire.Marshal(frame)
	if err != nil {
		c.s.log.Warn("daemon: encode a frame", "error", err)
		return false
	}
	select {
	case c.out <- line:
		return true
	case <-c.ctx.Done():
		return false
	}
}

func (c *conn) push(kind, key string, value any) bool {
	data, err := wire.Marshal(value)
	if err != nil {
		c.s.log.Warn("daemon: encode a push", "push", kind, "error", err)
		return false
	}
	return c.pushRaw(kind, key, data)
}

func (c *conn) pushRaw(kind, key string, data wire.Raw) bool {
	return c.send(wire.Frame{Push: kind, Key: key, Data: data})
}

func (c *conn) notice(level, message string) {
	c.push(wire.PushNotice, "", wire.Notice{Level: level, Message: message})
}

func (c *conn) reply(req wire.Frame, result any, err error) {
	if req.ID == 0 {
		if err != nil {
			c.notice("error", err.Error())
		}
		return
	}
	frame := wire.Frame{ID: req.ID}
	if err != nil {
		frame.Error = wire.Fail(err)
	} else {
		data, encErr := wire.Marshal(result)
		if encErr != nil {
			frame.Error = wire.Fail(encErr)
		} else {
			frame.Result = data
		}
	}
	c.send(frame)
}

// orderedLimit bounds one ordered request, so one that hangs does not keep a
// connection that ended.
const orderedLimit = time.Minute

// inOrder handles the ordered requests one after another, also those still
// waiting when the frontend left, until the daemon itself ends.
func (c *conn) inOrder(serving context.Context) {
	for frame := range c.ordered {
		if serving.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(serving, orderedLimit)
		result, err := c.handle(ctx, frame)
		cancel()
		c.reply(frame, result, err)
	}
}

func (c *conn) dispatch(frame wire.Frame) {
	switch frame.Method {
	case wire.Hello, wire.Ping, wire.Cancel, wire.Unsubscribe, wire.RunDetach, wire.JournalWrite, wire.JournalClose:
		result, err := c.handle(c.ctx, frame)
		c.reply(frame, result, err)
	case wire.RunSteer, wire.RunFollowUp, wire.RunPermit, wire.RunAnswer, wire.RunModel, wire.RunUnpin, wire.RunEffort, wire.RunRename, wire.RunSteeringMode, wire.RunFollowUpMode,
		wire.ConfigSet, wire.ConfigUnset, wire.ConfigSetChain, wire.ConfigResetChain, wire.ConfigResetChains,
		wire.SetupStart, wire.SetupAnswer, wire.SetupLeave, wire.SetupSkip, wire.SetupSeen:
		select {
		case c.ordered <- frame:
		case <-c.ctx.Done():
		}
	default:
		ctx, cancel := context.WithCancel(c.ctx)
		if frame.ID != 0 {
			c.mu.Lock()
			c.inflight[frame.ID] = cancel
			c.mu.Unlock()
		}
		c.wg.Go(func() {
			defer cancel()
			result, err := c.handle(ctx, frame)
			if frame.ID != 0 {
				c.mu.Lock()
				delete(c.inflight, frame.ID)
				c.mu.Unlock()
			}
			if ctx.Err() != nil && c.ctx.Err() == nil {
				err = wire.ErrCanceled
			}
			c.reply(frame, result, err)
			if attached, ok := result.(wire.Attached); ok && err == nil {
				c.follow(attached.RunID)
			}
			if frame.Method == wire.Stop && err == nil {
				c.s.opts.Stop()
			}
		})
	}
}

func (c *conn) cleanup() {
	c.mu.Lock()
	runs := c.runs
	c.runs = map[string]*attachment{}
	topics := c.topics
	c.topics = nil
	journals := c.journals
	c.journals = map[uint64]*settings.SessionJournal{}
	c.mu.Unlock()
	for _, a := range runs {
		a.stop()
	}
	for _, t := range topics {
		t.leave(c)
	}
	for _, journal := range journals {
		if err := journal.Close(false); err != nil {
			c.s.log.Warn("daemon: close a journal", "error", err)
		}
	}
}

func decode[T any](frame wire.Frame) (T, error) {
	var params T
	if len(frame.Params) == 0 {
		return params, nil
	}
	if err := wire.Unmarshal(frame.Params, &params); err != nil {
		return params, fmt.Errorf("%s: %w", frame.Method, err)
	}
	return params, nil
}
