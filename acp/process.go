package acp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
)

const (
	stderrLimit    = 64 * 1024
	closeStdinWait = 2 * time.Second
	termWait       = 3 * time.Second
)

type Command interface {
	Wait() error
	Kill() error
	Signal(os.Signal) error
}

type Starter func(ctx context.Context, cfg Config, args []string) (io.ReadCloser, io.WriteCloser, Command, error)

type Config struct {
	Path      string
	Args      []string
	RawArgs   bool
	Dir       string
	Env       []string
	AddDirs   []string
	Agent     string
	GeminiDir string
	LogFile   string
	Handler   ClientHandler
	Starter   Starter
	Stderr    io.Writer
}

func (c Config) Flags() []string {
	flags := []string{"acp"}
	for _, dir := range c.AddDirs {
		flags = append(flags, "--add-dir", dir)
	}
	if c.Agent != "" {
		flags = append(flags, "--agent", c.Agent)
	}
	if c.GeminiDir != "" {
		flags = append(flags, "--gemini-dir", c.GeminiDir)
	}
	if c.LogFile != "" {
		flags = append(flags, "--log-file", c.LogFile)
	}
	return flags
}

func (c Config) argv() []string {
	if c.RawArgs {
		return c.Args
	}
	args := c.Flags()
	return append(args, c.Args...)
}

type ringBuffer struct {
	mu   sync.Mutex
	buf  []byte
	pos  int
	full bool
	max  int
}

func newRingBuffer(max int) *ringBuffer {
	if max <= 0 {
		max = stderrLimit
	}
	return &ringBuffer{max: max}
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if r.buf == nil {
		r.buf = make([]byte, r.max)
	}
	if n >= r.max {
		copy(r.buf, p[n-r.max:])
		r.pos = 0
		r.full = true
		return n, nil
	}
	written := copy(r.buf[r.pos:], p)
	if written < n {
		copy(r.buf, p[written:])
		r.full = true
	}
	r.pos = (r.pos + n) % r.max
	if r.pos == 0 {
		r.full = true
	}
	return n, nil
}

func (r *ringBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.buf == nil {
		return ""
	}
	if !r.full {
		return string(r.buf[:r.pos])
	}
	ordered := make([]byte, 0, r.max)
	ordered = append(ordered, r.buf[r.pos:]...)
	ordered = append(ordered, r.buf[:r.pos]...)
	return string(ordered)
}

type Process struct {
	Agent  *Agent
	Conn   *Conn
	Stderr *ringBuffer

	command   Command
	stdin     io.WriteCloser
	waitCh    chan struct{}
	closeOnce sync.Once
	closeErr  error
	wg        sync.WaitGroup
	mu        sync.Mutex
	waitErr   error
}

func Spawn(ctx context.Context, cfg Config) (*Process, error) {
	path := cfg.Path
	if path == "" {
		path = "agy"
	}
	cfg.Path = path
	for _, value := range []struct {
		name string
		path string
	}{{"gemini dir", cfg.GeminiDir}, {"log file", cfg.LogFile}} {
		if value.path != "" && !filepath.IsAbs(value.path) {
			return nil, fmt.Errorf("%w: %s %s", ErrRelativePath, value.name, value.path)
		}
	}
	stderr := newRingBuffer(stderrLimit)
	if cfg.Stderr != nil {
		cfg.Stderr = io.MultiWriter(stderr, cfg.Stderr)
	} else {
		cfg.Stderr = stderr
	}
	starter := cfg.Starter
	if starter == nil {
		starter = ExecStarter
	}
	stdout, stdin, command, err := starter(ctx, cfg, cfg.argv())
	if err != nil {
		return nil, err
	}
	conn := NewConn(ctx, stdout, stdin)
	process := &Process{
		Agent:   NewAgent(conn, cfg.Handler),
		Conn:    conn,
		Stderr:  stderr,
		command: command,
		stdin:   stdin,
		waitCh:  make(chan struct{}),
	}
	process.wg.Go(func() {
		err := command.Wait()
		process.mu.Lock()
		process.waitErr = err
		process.mu.Unlock()
		close(process.waitCh)
	})
	return process, nil
}

func (p *Process) Wait(ctx context.Context) error {
	select {
	case <-p.waitCh:
	case <-ctx.Done():
		return ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func (p *Process) Close(ctx context.Context) error {
	p.closeOnce.Do(func() {
		p.closeErr = p.close(ctx)
	})
	return p.closeErr
}

func (p *Process) close(ctx context.Context) error {
	var err error
	if p.stdin != nil {
		err = errors.Join(err, errs.IgnoreClosed(p.stdin.Close()))
	}
	exited, waitErr := p.waitExit(ctx, closeStdinWait)
	if !exited {
		if waitErr != nil {
			err = errors.Join(err, p.kill(), waitErr, p.waitKill(ctx))
		} else {
			err = errors.Join(err, p.terminate())
			exited, waitErr = p.waitExit(ctx, termWait)
			if !exited {
				err = errors.Join(err, p.kill(), waitErr, p.waitKill(ctx))
			}
		}
	}
	err = errors.Join(err, errs.IgnoreClosed(p.Conn.Close()))
	err = errors.Join(err, p.Conn.Wait(ctx))
	return err
}

func (p *Process) waitExit(ctx context.Context, d time.Duration) (bool, error) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-p.waitCh:
		return true, nil
	case <-t.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (p *Process) waitKill(ctx context.Context) error {
	select {
	case <-p.waitCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Process) terminate() error {
	if p.command == nil {
		return nil
	}
	return errs.IgnoreClosed(termTree(p.command))
}

func (p *Process) kill() error {
	if p.command == nil {
		return nil
	}
	return errs.IgnoreClosed(killTree(p.command))
}

func (p *Process) Kill() error {
	if p.command == nil {
		return nil
	}
	return killTree(p.command)
}

func processOf(cmd Command) *os.Process {
	switch value := cmd.(type) {
	case execCommand:
		if value.cmd != nil {
			return value.cmd.Process
		}
	case *execCommand:
		if value != nil && value.cmd != nil {
			return value.cmd.Process
		}
	}
	return nil
}

func (p *Process) ExitErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func ExecStarter(ctx context.Context, cfg Config, args []string) (io.ReadCloser, io.WriteCloser, Command, error) {
	cmd := exec.CommandContext(ctx, cfg.Path, args...)
	setProcAttr(cmd)
	cmd.Dir = cfg.Dir
	if cfg.Env != nil {
		cmd.Env = cfg.Env
	} else {
		cmd.Env = os.Environ()
	}
	if cfg.Stderr != nil {
		cmd.Stderr = cfg.Stderr
	}
	cmd.Cancel = func() error {
		return killProcessGroup(cmd.Process)
	}
	cmd.WaitDelay = termWait
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, errors.Join(err, stdoutR.Close(), stdoutW.Close())
	}
	cmd.Stdout = stdoutW
	cmd.Stdin = stdinR
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, errors.Join(err, stdoutR.Close(), stdoutW.Close(), stdinR.Close(), stdinW.Close())
	}
	if err := errors.Join(stdoutW.Close(), stdinR.Close()); err != nil {
		return nil, nil, nil, errors.Join(err, stdoutR.Close(), stdinW.Close(), errs.IgnoreClosed(cmd.Process.Kill()), errs.IgnoreClosed(cmd.Wait()))
	}
	return stdoutR, stdinW, execCommand{cmd: cmd}, nil
}

type execCommand struct {
	cmd *exec.Cmd
}

func (c execCommand) Wait() error {
	return c.cmd.Wait()
}

func (c execCommand) Kill() error {
	if c.cmd.Process == nil {
		return nil
	}
	return c.cmd.Process.Kill()
}

func (c execCommand) Signal(sig os.Signal) error {
	if c.cmd.Process == nil {
		return nil
	}
	return c.cmd.Process.Signal(sig)
}
