package external

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

const (
	stderrLimit      = 16 << 10
	closeRPCTimeout  = 2 * time.Second
	processKillGrace = process.KillGrace
	eofExitGrace     = 500 * time.Millisecond
	stdoutDrainGrace = 500 * time.Millisecond
)

type childProcess struct {
	name   string
	stdout *os.File
	stdin  *os.File
	stderr *stderrBuffer
	tree   *process.ProcTree
	rpc    *rpcConn

	done      chan struct{}
	readDone  chan struct{}
	loopsDone chan struct{}
	exited    chan struct{}
	wg        sync.WaitGroup
	waitErr   error
	treeErr   error

	closeStdoutOnce sync.Once
	stdoutErr       error

	closeOnce sync.Once
	closeErr  error
}

func startProcess(m *Manifest, dir string, baseEnv []string) (*childProcess, error) {
	stderr := &stderrBuffer{}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(err, stdoutR.Close(), stdoutW.Close())
	}
	cmd := exec.Command(m.Command, m.Args...)
	cmd.Dir = dir
	cmd.Env = envList(baseEnv, m.Env)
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
	p := &childProcess{
		name:      m.Name,
		stdout:    stdoutR,
		stdin:     stdinW,
		stderr:    stderr,
		tree:      tree,
		done:      make(chan struct{}),
		readDone:  make(chan struct{}),
		loopsDone: make(chan struct{}),
		exited:    make(chan struct{}),
	}
	p.rpc = newRPCConn(stdoutR, stdinW)
	p.rpc.onEOF = p.exitOrDefault
	p.wg.Go(func() {
		var loops sync.WaitGroup
		loops.Go(func() {
			defer close(p.readDone)
			p.rpc.readLoop()
		})
		loops.Go(p.rpc.writeLoop)
		loops.Wait()
		close(p.loopsDone)
	})
	p.wg.Go(func() {
		p.waitErr = cmd.Wait()
		if tree != nil {
			if killErr := tree.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
				p.treeErr = killErr
			}
			if closeErr := tree.Close(); closeErr != nil {
				p.treeErr = errors.Join(p.treeErr, closeErr)
			}
		}
		close(p.exited)
		p.drainReader()
		p.rpc.failAll(p.exitError())
		close(p.done)
	})
	return p, nil
}

func (p *childProcess) drainReader() {
	timer := time.NewTimer(stdoutDrainGrace)
	defer timer.Stop()
	select {
	case <-p.readDone:
	case <-timer.C:
	}
}

func (p *childProcess) closeStdout() {
	p.closeStdoutOnce.Do(func() {
		if p.stdout == nil {
			return
		}
		if err := p.stdout.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			p.stdoutErr = err
		}
	})
}

type processExitError struct {
	err    error
	stderr string
}

func (e *processExitError) Error() string {
	switch {
	case e.err != nil && e.stderr != "":
		return fmt.Sprintf("process exited: %v: %s", e.err, e.stderr)
	case e.err != nil:
		return fmt.Sprintf("process exited: %v", e.err)
	case e.stderr != "":
		return fmt.Sprintf("process exited: %s", e.stderr)
	default:
		return "process exited"
	}
}

func (e *processExitError) Unwrap() error {
	return e.err
}

func (p *childProcess) exitError() error {
	return &processExitError{err: p.waitErr, stderr: strings.TrimSpace(p.stderr.String())}
}

func (p *childProcess) exitOrDefault() error {
	timer := time.NewTimer(eofExitGrace)
	defer timer.Stop()
	select {
	case <-p.exited:
		return p.exitError()
	case <-p.done:
		return p.exitError()
	case <-timer.C:
		return errConnClosed
	}
}

func (p *childProcess) call(ctx context.Context, timeout time.Duration, method string, params json.RawMessage) (json.RawMessage, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	result, err := p.rpc.call(callCtx, method, params)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("timeout: %w", err)
		}
		return nil, p.wrapError(method, err)
	}
	return result, nil
}

func (p *childProcess) callTimeout(timeout time.Duration, method string, params json.RawMessage) (json.RawMessage, error) {
	result, err := p.rpc.callTimeout(timeout, method, params)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("timeout: %w", err)
		}
		return nil, p.wrapError(method, err)
	}
	return result, nil
}

func (p *childProcess) wrapError(method string, err error) error {
	if err == nil {
		return nil
	}
	if text := strings.TrimSpace(p.stderr.String()); text != "" && !strings.Contains(err.Error(), text) {
		err = fmt.Errorf("%w: %s", err, text)
	}
	return fmt.Errorf("external driver %q: %s: %w", p.name, method, err)
}

func (p *childProcess) waitExit(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		return false
	}
	p.closeStdout()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		select {
		case <-p.loopsDone:
			return true
		default:
			return false
		}
	}
	loops := time.NewTimer(remaining)
	defer loops.Stop()
	select {
	case <-p.loopsDone:
		return true
	case <-loops.C:
		return false
	}
}

func (p *childProcess) Close() error {
	p.closeOnce.Do(func() { p.closeErr = p.close() })
	return p.closeErr
}

func (p *childProcess) close() error {
	var errs []error
	var closeErr error
	select {
	case <-p.done:
	default:
		_, closeErr = p.callTimeout(closeRPCTimeout, methodClose, nil)
	}
	stdinErr := p.stdin.Close()
	exited := p.waitExit(processKillGrace)
	if !exited {
		if p.tree != nil {
			if err := p.tree.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				errs = append(errs, err)
			}
		}
		exited = p.waitExit(processKillGrace)
		if !exited {
			errs = append(errs, errors.New("external driver did not exit after kill"))
		}
	}
	if stdinErr != nil && !errors.Is(stdinErr, os.ErrClosed) {
		errs = append(errs, stdinErr)
	}
	if closeErr != nil {
		var rpcErr *rpcError
		if errors.As(closeErr, &rpcErr) || errors.Is(closeErr, context.DeadlineExceeded) {
			errs = append(errs, closeErr)
		}
	}
	if exited && p.treeErr != nil {
		errs = append(errs, p.treeErr)
	}
	p.closeStdout()
	if p.stdoutErr != nil {
		errs = append(errs, p.stdoutErr)
	}
	return errors.Join(errs...)
}

func envList(base []string, overrides map[string]string) []string {
	env := slices.Clone(base)
	if len(env) == 0 {
		env = os.Environ()
	}
	for key, value := range overrides {
		env = append(env, key+"="+value)
	}
	return env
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
