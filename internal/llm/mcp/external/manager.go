package external

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/streamhttp"
)

const (
	stderrLimit     = 16 << 10
	closeWait       = time.Second
	writeStallGrace = 100 * time.Millisecond
)

var (
	ErrClosed          = errors.New("mcp external: manager closed")
	ErrServerNotFound  = errors.New("mcp server is not configured")
	ErrToolNotAllowed  = errors.New("tool is not allowed")
	ErrInvalidToolName = errors.New("invalid tool name")
)

type Client interface {
	Initialize(ctx context.Context) error
	ListTools(ctx context.Context) ([]mcp.Tool, error)
	CallTool(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error)
	Close() error
}

type Manager struct {
	mu      sync.Mutex
	closed  bool
	servers map[string]*serverEntry
}

type serverEntry struct {
	manager    *Manager
	name       string
	cfg        ServerConfig
	mu         sync.Mutex
	client     Client
	dialing    chan struct{}
	cancelDial context.CancelFunc
	dialWG     sync.WaitGroup
	closed     bool
}

func NewManager(cfg Config) *Manager {
	m := &Manager{servers: make(map[string]*serverEntry, len(cfg.MCPServers))}
	for name, server := range cfg.MCPServers {
		entry := &serverEntry{name: name, cfg: server}
		entry.manager = m
		m.servers[name] = entry
	}
	return m
}

func (m *Manager) ServerConfig(server string) (ServerConfig, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.servers[server]
	if !ok {
		return ServerConfig{}, false
	}
	return entry.cfg, true
}

func (m *Manager) ListTools(ctx context.Context, server string) ([]mcp.Tool, error) {
	if ctx == nil {
		return nil, mcp.ErrNilContext
	}
	entry, err := m.entry(server)
	if err != nil {
		return nil, err
	}
	client, err := entry.clientFor(ctx)
	if err != nil {
		return nil, err
	}
	callCtx, cancel, err := entry.callContext(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	tools, err := client.ListTools(callCtx)
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: tools/list: %w", server, err)
	}
	if !entry.cfg.TrustReadOnly {
		for i := range tools {
			tools[i].Annotations.ReadOnly = false
		}
	}
	return tools, nil
}

func (m *Manager) CallTool(ctx context.Context, server, tool string, args json.RawMessage) (mcp.Result, error) {
	if ctx == nil {
		return mcp.Result{}, mcp.ErrNilContext
	}
	entry, err := m.entry(server)
	if err != nil {
		return mcp.Result{}, err
	}
	if !validToken(tool) {
		return mcp.Result{}, fmt.Errorf("mcp server %q: %w: %q", server, ErrInvalidToolName, tool)
	}
	if !entry.allowsTool(tool) {
		return mcp.Result{}, fmt.Errorf("mcp server %q: %w: %q", server, ErrToolNotAllowed, tool)
	}
	client, err := entry.clientFor(ctx)
	if err != nil {
		return mcp.Result{}, err
	}
	callCtx, cancel, err := entry.callContext(ctx)
	if err != nil {
		return mcp.Result{}, err
	}
	defer cancel()
	result, err := client.CallTool(callCtx, tool, args)
	if err != nil {
		return mcp.Result{}, fmt.Errorf("mcp server %q: tools/call %s: %w", server, tool, err)
	}
	return result, nil
}

func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	entries := make([]*serverEntry, 0, len(m.servers))
	for _, entry := range m.servers {
		entries = append(entries, entry)
	}
	m.mu.Unlock()
	var errs []error
	for _, entry := range entries {
		if err := entry.close(); err != nil {
			errs = append(errs, fmt.Errorf("mcp server %q: %w", entry.name, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) entry(server string) (*serverEntry, error) {
	m.mu.Lock()
	entry := m.servers[server]
	m.mu.Unlock()
	if entry == nil {
		return nil, fmt.Errorf("%w: %q", ErrServerNotFound, server)
	}
	return entry, nil
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func (e *serverEntry) allowsTool(tool string) bool {
	return len(e.cfg.AllowTools) == 0 || slices.Contains(e.cfg.AllowTools, tool)
}

func (e *serverEntry) clientFor(ctx context.Context) (Client, error) {
	timeout, err := e.cfg.rpcTimeout()
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: %w", e.name, err)
	}
	for {
		e.mu.Lock()
		if e.closed || e.manager.isClosed() {
			e.mu.Unlock()
			return nil, ErrClosed
		}
		if e.client != nil {
			if clientAlive(e.client) {
				client := e.client
				e.mu.Unlock()
				return client, nil
			}
			stale := e.client
			e.client = nil
			e.dialWG.Add(1)
			e.mu.Unlock()
			closeErr := stale.Close()
			e.dialWG.Done()
			if closeErr != nil {
				return nil, fmt.Errorf("mcp server %q: close stale client: %w", e.name, closeErr)
			}
			continue
		}
		if wait := e.dialing; wait != nil {
			e.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		dialCtx, cancelDial := context.WithTimeout(ctx, timeout)
		wait := make(chan struct{})
		e.dialing = wait
		e.cancelDial = cancelDial
		e.dialWG.Add(1)
		e.mu.Unlock()

		client, dialErr := e.dial(dialCtx)
		cancelDial()

		e.mu.Lock()
		e.cancelDial = nil
		if dialErr != nil {
			e.dialing = nil
			close(wait)
			e.mu.Unlock()
			e.dialWG.Done()
			return nil, dialErr
		}
		if e.closed || e.manager.isClosed() {
			e.mu.Unlock()
			closeErr := client.Close()
			e.mu.Lock()
			e.dialing = nil
			close(wait)
			e.mu.Unlock()
			e.dialWG.Done()
			if closeErr != nil {
				return nil, errors.Join(ErrClosed, closeErr)
			}
			return nil, ErrClosed
		}
		e.client = client
		e.dialing = nil
		close(wait)
		e.mu.Unlock()
		e.dialWG.Done()
		return client, nil
	}
}

func (e *serverEntry) dial(ctx context.Context) (Client, error) {
	client, err := newClient(ctx, e.cfg)
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: %w", e.name, err)
	}
	if err := client.Initialize(ctx); err != nil {
		closeErr := client.Close()
		return nil, errors.Join(fmt.Errorf("mcp server %q: initialize: %w", e.name, err), closeErr)
	}
	return client, nil
}

func clientAlive(client Client) bool {
	check, ok := client.(interface{ alive() bool })
	if !ok {
		return true
	}
	return check.alive()
}

func (e *serverEntry) callContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	timeout, err := e.cfg.rpcTimeout()
	if err != nil {
		return nil, nil, fmt.Errorf("mcp server %q: %w", e.name, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	return callCtx, cancel, nil
}

func (e *serverEntry) close() error {
	e.mu.Lock()
	e.closed = true
	client := e.client
	e.client = nil
	cancelDial := e.cancelDial
	e.mu.Unlock()
	if cancelDial != nil {
		cancelDial()
	}
	e.dialWG.Wait()
	if client == nil {
		return nil
	}
	return client.Close()
}

func newClient(ctx context.Context, cfg ServerConfig) (Client, error) {
	hasCommand := cfg.Command != ""
	hasURL := cfg.URL != ""
	if hasCommand == hasURL {
		return nil, errors.New("mcp server must set exactly one of command or url")
	}
	if hasURL {
		return streamhttp.New(cfg.URL, cfg.Headers, nil)
	}
	return newStdioClient(ctx, cfg)
}

type stdioClient struct {
	conn     *mcp.Conn
	tree     *process.ProcTree
	stderr   *stderrBuffer
	writes   *writeTracker
	done     chan struct{}
	wg       sync.WaitGroup
	waitErr  error
	killErr  error
	once     sync.Once
	closeErr error
}

func newStdioClient(ctx context.Context, cfg ServerConfig) (*stdioClient, error) {
	stderr := &stderrBuffer{}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(err, stdoutR.Close(), stdoutW.Close())
	}
	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Env = envList(cfg.Env)
	cmd.Stdout = stdoutW
	cmd.Stdin = stdinR
	cmd.Stderr = stderr
	process.PrepareCmd(cmd)
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, stdoutR.Close(), stdoutW.Close(), stdinR.Close(), stdinW.Close())
	}
	if err := errors.Join(stdoutW.Close(), stdinR.Close()); err != nil {
		return nil, errors.Join(err, stdoutR.Close(), stdinW.Close(), base.IgnoreClosed(cmd.Process.Kill()), base.IgnoreClosed(cmd.Wait()))
	}
	tree, attachErr := process.AttachProcTree(cmd.Process)
	if attachErr != nil && !errors.Is(attachErr, os.ErrProcessDone) {
		return nil, errors.Join(attachErr, stdoutR.Close(), stdinW.Close(), base.IgnoreClosed(cmd.Process.Kill()), base.IgnoreClosed(cmd.Wait()))
	}
	writes := &writeTracker{w: stdinW}
	client := &stdioClient{
		conn:   mcp.NewConn(context.WithoutCancel(ctx), stdoutR, writes, mcp.ServerInfo{}),
		tree:   tree,
		stderr: stderr,
		writes: writes,
		done:   make(chan struct{}),
	}
	client.wg.Go(func() {
		client.waitErr = cmd.Wait()
		if killErr := tree.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			client.killErr = killErr
		}
		close(client.done)
	})
	return client, nil
}

func (c *stdioClient) Initialize(ctx context.Context) error {
	return c.wrapError(c.call(ctx, c.conn.Initialize))
}

func (c *stdioClient) ListTools(ctx context.Context) ([]mcp.Tool, error) {
	var tools []mcp.Tool
	err := c.call(ctx, func(callCtx context.Context) error {
		var callErr error
		tools, callErr = c.conn.ListTools(callCtx)
		return callErr
	})
	if err != nil {
		return nil, c.wrapError(err)
	}
	return tools, nil
}

func (c *stdioClient) CallTool(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error) {
	var result mcp.Result
	err := c.call(ctx, func(callCtx context.Context) error {
		var callErr error
		result, callErr = c.conn.CallTool(callCtx, name, args)
		return callErr
	})
	if err != nil {
		return mcp.Result{}, c.wrapError(err)
	}
	return result, nil
}

func (c *stdioClient) call(ctx context.Context, fn func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		done <- fn(ctx)
	})
	defer wg.Wait()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	cause := ctx.Err()
	timer := time.NewTimer(writeStallGrace)
	defer timer.Stop()
	for {
		select {
		case err := <-done:
			return errors.Join(cause, err)
		case <-timer.C:
			select {
			case err := <-done:
				return errors.Join(cause, err)
			default:
			}
			if !c.writes.inFlight() {
				timer.Reset(writeStallGrace)
				continue
			}
			closeErr := c.conn.Close()
			return errors.Join(cause, closeErr, <-done)
		}
	}
}

func (c *stdioClient) alive() bool {
	select {
	case <-c.done:
		return false
	case <-c.conn.Done():
		return false
	default:
		return true
	}
}

func (c *stdioClient) Close() error {
	c.once.Do(func() {
		connErr := c.conn.Close()
		waitErr, exited := c.waitExit(closeWait)
		var errs []error
		if !exited {
			if killErr := c.tree.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
				errs = append(errs, killErr)
			}
			waitErr, exited = c.waitExit(process.KillGrace)
			if !exited {
				errs = append(errs, errors.New("mcp stdio server did not exit after kill"))
			}
		}
		if closeErr := c.tree.Close(); closeErr != nil {
			errs = append(errs, closeErr)
		}
		if exited && c.killErr != nil {
			errs = append(errs, c.killErr)
		}
		if waitErr != nil && !isExitError(waitErr) {
			errs = append(errs, waitErr)
		}
		c.closeErr = errors.Join(append([]error{connErr}, errs...)...)
	})
	return c.closeErr
}

func (c *stdioClient) waitExit(timeout time.Duration) (error, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.done:
		c.wg.Wait()
		return c.waitErr, true
	case <-timer.C:
		return nil, false
	}
}

func (c *stdioClient) wrapError(err error) error {
	if err == nil {
		return nil
	}
	if text := strings.TrimSpace(c.stderr.String()); text != "" {
		return fmt.Errorf("%w: %s", err, text)
	}
	return err
}

func isExitError(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr)
}

func envList(overrides map[string]string) []string {
	env := os.Environ()
	for key, value := range overrides {
		env = append(env, key+"="+value)
	}
	return env
}

type writeTracker struct {
	w      io.WriteCloser
	mu     sync.Mutex
	active int
}

func (t *writeTracker) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.active++
	t.mu.Unlock()
	n, err := t.w.Write(p)
	t.mu.Lock()
	t.active--
	t.mu.Unlock()
	return n, err
}

func (t *writeTracker) Close() error {
	return t.w.Close()
}

func (t *writeTracker) inFlight() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active > 0
}

type stderrBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *stderrBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	captured := p
	if room := stderrLimit - b.buf.Len(); room <= 0 {
		captured = nil
	} else if len(captured) > room {
		captured = captured[:room]
	}
	if len(captured) > 0 {
		if _, err := b.buf.Write(captured); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (b *stderrBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
