package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/jsonrpc"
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
	stderr *process.Head
	tree   *process.ProcTree
	rpc    *jsonrpc.Conn

	done    chan struct{}
	exited  chan struct{}
	wg      sync.WaitGroup
	waitErr error
	treeErr error

	closeStdoutOnce sync.Once
	stdoutErr       error

	closeOnce sync.Once
	closeErr  error
}

func startProcess(m *Manifest, dir string, baseEnv []string) (*childProcess, error) {
	stderr := &process.Head{Limit: stderrLimit}
	cmd := exec.Command(m.Command, m.Args...)
	cmd.Dir = dir
	cmd.Env = process.WithEnv(baseEnv, m.Env)
	cmd.Stderr = stderr
	child, err := process.StartPiped(cmd)
	if err != nil {
		return nil, err
	}
	tree := child.Tree
	p := &childProcess{
		name:   m.Name,
		stdout: child.Stdout,
		stdin:  child.Stdin,
		stderr: stderr,
		tree:   tree,
		done:   make(chan struct{}),
		exited: make(chan struct{}),
	}
	p.rpc = newRPCConn(child.Stdout, child.Stdin, p.exitOrDefault)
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
		p.rpc.Fail(p.exitError())
		close(p.done)
	})
	return p, nil
}

func (p *childProcess) drainReader() {
	timer := time.NewTimer(stdoutDrainGrace)
	defer timer.Stop()
	select {
	case <-p.rpc.Done():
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
	var sent any
	if params != nil {
		sent = params
	}
	result, err := p.rpc.Call(callCtx, method, sent)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("timeout: %w", err)
		}
		return nil, p.wrapError(method, err)
	}
	return result, nil
}

func (p *childProcess) callTimeout(timeout time.Duration, method string, params json.RawMessage) (json.RawMessage, error) {
	return p.call(context.Background(), timeout, method, params)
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
		case <-p.rpc.Done():
			return true
		default:
			return false
		}
	}
	reading := time.NewTimer(remaining)
	defer reading.Stop()
	select {
	case <-p.rpc.Done():
		return true
	case <-reading.C:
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
		var rpcErr *jsonrpc.Error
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
