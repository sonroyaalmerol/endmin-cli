package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/rpc"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
)

func (c *conn) handle(ctx context.Context, frame wire.Frame) (any, error) {
	switch frame.Method {
	case wire.Hello:
		return c.greet(frame)
	case wire.Ping:
		return struct{}{}, nil
	case wire.Stop:
		if c.s.opts.Stop == nil {
			return nil, errors.New("this daemon is not stopped from a frontend")
		}
		// dispatch stops the daemon once the answer is on its way.
		return struct{}{}, nil
	case wire.Cancel:
		p, err := decode[wire.CancelParams](frame)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		cancel := c.inflight[p.ID]
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return struct{}{}, nil
	case wire.ScreenOpen:
		p, err := decode[wire.OpenParams](frame)
		if err != nil {
			return nil, err
		}
		return struct{}{}, c.openScreen(p)
	case wire.ScreenEvent:
		p, err := decode[wire.EventParams](frame)
		if err != nil {
			return nil, err
		}
		h := c.screen(p.Screen)
		if h == nil {
			return nil, errNoScreen
		}
		h.TakeEvent(p.N, p.Event, c.local)
		return struct{}{}, nil
	case wire.ScreenClose:
		p, err := decode[wire.ScreenParams](frame)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		h := c.screens[p.Screen]
		delete(c.screens, p.Screen)
		c.mu.Unlock()
		if h != nil {
			h.leave()
			h.Quit()
		}
		return struct{}{}, nil
	case wire.RPCOpen, wire.RPCWrite, wire.RPCClose:
		p, err := decode[wire.RPCParams](frame)
		if err != nil {
			return nil, err
		}
		return struct{}{}, c.handleRPC(frame.Method, p)
	case wire.GitSignIn, wire.GitRefused:
		return c.handleGit(ctx, frame)
	}
	return nil, fmt.Errorf("no method %q", frame.Method)
}

func (c *conn) greet(frame wire.Frame) (any, error) {
	p, err := decode[wire.HelloParams](frame)
	if err != nil {
		return nil, err
	}
	if p.Version != wire.Version {
		return nil, fmt.Errorf("%w: %d, the frontend %d", wire.ErrVersion, wire.Version, p.Version)
	}
	if c.local {
		c.viewer = preview.Viewer{Kind: preview.Local}
		if at, ok := preview.FromSSH(p.SSH); ok {
			c.viewer = at
		} else if p.SSH != "" {
			// The browser is elsewhere, and cannot come the way ssh did.
			c.viewer = preview.Viewer{Kind: preview.Tailnet}
		}
	}
	c.mu.Lock()
	c.hello = true
	c.mu.Unlock()
	opts := c.s.opts
	out := wire.HelloResult{Version: wire.Version, Build: opts.Build, AgentDir: opts.AgentDir, Home: opts.Home, Local: c.local, Runs: len(opts.Core.Runs())}
	if opts.Web != nil {
		out.Web = opts.Web()
	}
	if opts.Tailnet != nil {
		out.Tailnet = opts.Tailnet()
	}
	return out, nil
}

var errNoScreen = errors.New("there is no such screen; open it again")

// held is a screen this connection shows.
type held struct {
	*app.Screen
	stop context.CancelFunc
	// release counts the frontend out.
	release func()
}

func (h *held) leave() {
	h.stop()
	h.release()
}

func (c *conn) screen(id string) *held {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.screens[id]
}

func (c *conn) openScreen(p wire.OpenParams) error {
	if p.ID == "" {
		return errors.New("a screen needs a name")
	}
	if old := c.screen(p.ID); old != nil {
		old.leave()
	}
	ctx, cancel := context.WithCancel(c.ctx)
	screen, release := c.s.opts.Screens.Open(p.Begin, c.viewer)
	h := &held{Screen: screen, stop: cancel, release: release}
	c.mu.Lock()
	c.screens[p.ID] = h
	c.mu.Unlock()
	c.wg.Go(func() { c.follow(ctx, h, p) })
	return nil
}

// follow pushes a screen's changes. While the link is busy they gather, and
// what streamed in between goes out as one.
func (c *conn) follow(ctx context.Context, h *held, p wire.OpenParams) {
	seq := p.Since
	run := p.Run
	for {
		patches, last, wake := h.Since(seq)
		now := h.Run()
		if len(patches) > 0 || now != run {
			run, seq = now, last
			if !c.push(wire.PushScreen, p.ID, wire.Changes{Seq: last, Patches: join(patches), Run: run}) {
				return
			}
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return
		case <-h.Done():
			return
		}
	}
}

// rpcPipe is a JSON-RPC server on a connection, and what it reads from.
type rpcPipe struct {
	in   *io.PipeWriter
	stop context.CancelFunc
}

func (p *rpcPipe) end() {
	if p == nil {
		return
	}
	p.stop()
	if err := p.in.Close(); err != nil {
		return
	}
}

type rpcOut struct{ c *conn }

func (o rpcOut) Write(data []byte) (int, error) {
	if !o.c.push(wire.PushRPC, "", data) {
		return 0, io.ErrClosedPipe
	}
	return len(data), nil
}

func (c *conn) handleRPC(method string, p wire.RPCParams) error {
	c.mu.Lock()
	pipe := c.rpc
	c.mu.Unlock()
	if method == wire.RPCOpen {
		if pipe != nil {
			return errors.New("this connection has a JSON-RPC server already")
		}
		ctx, cancel := context.WithCancel(c.ctx)
		r, w := io.Pipe()
		c.mu.Lock()
		c.rpc = &rpcPipe{in: w, stop: cancel}
		c.mu.Unlock()
		opts := c.s.opts.RPC
		opts.Model = p.Model
		c.wg.Go(func() {
			err := rpc.ServeOn(ctx, r, rpcOut{c}, rpc.ForCore(c.s.opts.Core), opts)
			if err != nil && ctx.Err() == nil {
				c.s.log.Debug("daemon: json-rpc", "error", err)
			}
			// An empty push says that it is over.
			c.push(wire.PushRPC, "", []byte{})
			if err := r.Close(); err != nil {
				c.s.log.Debug("daemon: json-rpc", "error", err)
			}
		})
		return nil
	}
	if pipe == nil {
		return errors.New("open a JSON-RPC server first")
	}
	if method == wire.RPCClose {
		return pipe.in.Close()
	}
	_, err := pipe.in.Write(p.Data)
	return err
}

// handleGit signs git in for a program of this machine; a frontend on
// another one has no business with the passwords.
func (c *conn) handleGit(ctx context.Context, frame wire.Frame) (any, error) {
	credentials := c.s.opts.Git
	if credentials == nil {
		return nil, errors.New("this daemon signs nobody in")
	}
	if !c.local {
		return nil, errors.New("only this machine's git is signed in")
	}
	p, err := decode[wire.GitCredential](frame)
	if err != nil {
		return nil, err
	}
	if frame.Method == wire.GitRefused {
		return struct{}{}, credentials.Refused(ctx, p.Host, p.Password)
	}
	user, password, err := credentials.Get(ctx, p.Host, p.Repository)
	if err != nil {
		return nil, err
	}
	return wire.GitCredential{Host: p.Host, User: user, Password: password}, nil
}
