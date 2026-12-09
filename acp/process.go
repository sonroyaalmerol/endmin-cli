package acp

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/errs"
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
	Path    string
	Args    []string
	Dir     string
	Env     []string
	AddDirs []string
	Handler ClientHandler
	Starter Starter
	Stderr  io.Writer
}

func (c Config) Flags() []string {
	flags := []string{"acp"}
	for _, dir := range c.AddDirs {
		flags = append(flags, "--add-dir", dir)
	}
	return flags
}

func (c Config) argv() []string {
	args := c.Flags()
	return append(args, c.Args...)
}

type ringBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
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
	r.buf = append(r.buf, p...)
	if len(r.buf) > r.max {
		r.buf = append([]byte(nil), r.buf[len(r.buf)-r.max:]...)
	}
	return len(p), nil
}

func (r *ringBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.buf)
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
			err = errors.Join(err, p.signal(syscall.SIGKILL), waitErr)
			p.waitKill(ctx)
		} else {
			err = errors.Join(err, p.signal(syscall.SIGTERM))
			exited, waitErr = p.waitExit(ctx, termWait)
			if !exited {
				err = errors.Join(err, p.signal(syscall.SIGKILL), waitErr)
				p.waitKill(ctx)
			}
		}
	}
	err = errors.Join(err, errs.IgnoreClosed(p.Conn.Close()))
	if waitErr := p.Conn.Wait(ctx); !errors.Is(waitErr, ctx.Err()) {
		err = errors.Join(err, waitErr)
	}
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

func (p *Process) waitKill(ctx context.Context) {
	select {
	case <-p.waitCh:
	case <-ctx.Done():
	}
}

func (p *Process) signal(sig os.Signal) error {
	if p.command == nil {
		return nil
	}
	err := errs.IgnoreClosed(p.command.Signal(sig))
	if err == nil {
		return nil
	}
	if sig == syscall.SIGKILL {
		return errors.Join(err, errs.IgnoreClosed(p.command.Kill()))
	}
	return err
}

func (p *Process) Kill() error {
	if p.command == nil {
		return nil
	}
	return p.command.Kill()
}

func (p *Process) ExitErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func ExecStarter(ctx context.Context, cfg Config, args []string) (io.ReadCloser, io.WriteCloser, Command, error) {
	cmd := exec.CommandContext(ctx, cfg.Path, args...)
	cmd.Dir = cfg.Dir
	if len(cfg.Env) > 0 {
		cmd.Env = cfg.Env
	} else {
		cmd.Env = os.Environ()
	}
	if cfg.Stderr != nil {
		cmd.Stderr = cfg.Stderr
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGTERM)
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
