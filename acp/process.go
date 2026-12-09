package acp

import (
	"context"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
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
	conn := NewConn(stdout, stdin)
	process := &Process{
		Agent:   NewAgent(conn, cfg.Handler),
		Conn:    conn,
		Stderr:  stderr,
		command: command,
		stdin:   stdin,
		waitCh:  make(chan struct{}),
	}
	go func() {
		err := command.Wait()
		process.mu.Lock()
		process.waitErr = err
		process.mu.Unlock()
		close(process.waitCh)
	}()
	return process, nil
}

func (p *Process) Wait() error {
	<-p.waitCh
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func (p *Process) Close() error {
	var err error
	p.closeOnce.Do(func() {
		if p.stdin != nil {
			p.stdin.Close()
		}
		select {
		case <-p.waitCh:
		case <-time.After(closeStdinWait):
			p.signal(syscall.SIGTERM)
			select {
			case <-p.waitCh:
			case <-time.After(termWait):
				p.signal(syscall.SIGKILL)
				<-p.waitCh
			}
		}
		p.Conn.Close()
	})
	return err
}

func (p *Process) signal(sig os.Signal) {
	if p.command == nil {
		return
	}
	if err := p.command.Signal(sig); err != nil {
		if sig == syscall.SIGKILL {
			p.command.Kill()
		}
	}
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
		stdoutR.Close()
		stdoutW.Close()
		return nil, nil, nil, err
	}
	cmd.Stdout = stdoutW
	cmd.Stdin = stdinR
	if err := cmd.Start(); err != nil {
		stdoutR.Close()
		stdoutW.Close()
		stdinR.Close()
		stdinW.Close()
		return nil, nil, nil, err
	}
	stdoutW.Close()
	stdinR.Close()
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
