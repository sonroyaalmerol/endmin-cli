package procexec

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
	"github.com/sonroyaalmerol/endmin-cli/internal/proctree"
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
	proctree.Prepare(cmd)
	var treeMu sync.Mutex
	var tree *proctree.Tree
	cmd.Cancel = func() error {
		treeMu.Lock()
		attached := tree
		treeMu.Unlock()
		if attached != nil {
			return attached.Kill()
		}
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return KillGroup(cmd)
	}
	cmd.WaitDelay = KillGrace
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	attached, attachErr := proctree.Attach(cmd.Process)
	treeMu.Lock()
	tree = attached
	treeMu.Unlock()
	runErr := cmd.Wait()
	treeErr := errors.Join(errs.IgnoreClosed(attachErr), tree.Close())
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
			return Result{}, errors.Join(runErr, treeErr)
		}
	}
	return result, treeErr
}

// KillGroup kills the process group of cmd, which must have been prepared by
// proctree.Prepare.
func KillGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	return proctree.KillGroup(cmd.Process.Pid)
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
