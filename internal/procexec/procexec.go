package procexec

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	KillGrace   = 2 * time.Second
	DefaultCap  = 64 << 10
	ErrEmptyArg = "procexec: the argv is empty"
)

type Result struct {
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	Code       int    `json:"code"`
	Dropped    bool   `json:"dropped,omitempty"`
	TimedOut   bool   `json:"timedOut,omitempty"`
	ContextErr error  `json:"-"`
}

func Run(ctx context.Context, dir string, argv []string, env []string, timeout time.Duration, capBytes int) (Result, error) {
	if len(argv) == 0 || argv[0] == "" {
		return Result{}, errors.New(ErrEmptyArg)
	}
	if capBytes <= 0 {
		capBytes = DefaultCap
	}
	runCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	stdout := &CapWriter{Limit: capBytes}
	stderr := &CapWriter{Limit: capBytes}
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return KillGroup(cmd)
	}
	cmd.WaitDelay = KillGrace
	runErr := cmd.Run()
	result := Result{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		Dropped:    stdout.Dropped || stderr.Dropped,
		TimedOut:   errors.Is(runCtx.Err(), context.DeadlineExceeded),
		ContextErr: runCtx.Err(),
	}
	if runErr != nil {
		if exitError, ok := errors.AsType[*exec.ExitError](runErr); ok {
			result.Code = exitError.ExitCode()
		} else {
			return Result{}, runErr
		}
	}
	return result, nil
}

func KillGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

type CapWriter struct {
	Buf     bytes.Buffer
	Limit   int
	Dropped bool
}

func (w *CapWriter) Write(p []byte) (int, error) {
	total := len(p)
	room := w.Limit - w.Buf.Len()
	if room <= 0 {
		w.Dropped = true
		return total, nil
	}
	if len(p) > room {
		p = p[:room]
		w.Dropped = true
	}
	if _, err := w.Buf.Write(p); err != nil {
		return 0, err
	}
	return total, nil
}

func (w *CapWriter) String() string {
	return w.Buf.String()
}
