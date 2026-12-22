package process

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
)

const (
	KillGrace   = 2 * time.Second
	DefaultCap  = 64 << 10
	ErrEmptyArg = "procexec: the argv is empty"
)

type RunResult struct {
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	Code       int    `json:"code"`
	Dropped    bool   `json:"dropped,omitempty"`
	TimedOut   bool   `json:"timedOut,omitempty"`
	Started    bool   `json:"-"`
	ContextErr error  `json:"-"`
}

func RunCommand(ctx context.Context, dir string, argv []string, env []string, timeout time.Duration, capBytes int) (RunResult, error) {
	return RunCommandInput(ctx, dir, argv, env, timeout, capBytes, nil)
}

func RunCommandInput(ctx context.Context, dir string, argv []string, env []string, timeout time.Duration, capBytes int, input []byte) (RunResult, error) {
	if len(argv) == 0 || argv[0] == "" {
		return RunResult{}, errors.New(ErrEmptyArg)
	}
	if capBytes <= 0 {
		capBytes = DefaultCap
	}
	stdout := &CapWriter{Limit: capBytes}
	stderr := &CapWriter{Limit: capBytes}
	actual, err := sandbox.CommandArgs(ctx, dir, argv)
	if err != nil {
		return RunResult{}, err
	}
	// With a sandbox the child starts successfully even if the requested
	// program is missing. Resolve bare program names before crossing that
	// boundary so the host's installer still gets its one chance.
	if len(actual) != len(argv) && filepath.Base(argv[0]) == argv[0] {
		if err := base.EnsureProgram(ctx, argv[0]); err != nil {
			return RunResult{}, err
		}
	}
	// Installation and approval time do not consume the command timeout.
	runCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(runCtx, actual[0], actual[1:]...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	cmd.Dir = dir
	env, temp, err := NewTemp(env)
	if err != nil {
		return RunResult{}, err
	}
	var marker string
	cmd.Env, marker = Mark(env)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	PrepareCmd(cmd)
	var treeMu sync.Mutex
	var tree *ProcTree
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
		return KillCmdGroup(cmd)
	}
	cmd.WaitDelay = KillGrace
	if err := cmd.Start(); err != nil {
		if tempErr := temp.Close(true); tempErr != nil {
			return RunResult{}, errors.Join(err, tempErr)
		}
		again, err := base.GetProgram(ctx, argv[0], err)
		if again {
			return RunCommandInput(base.WithProgramGetter(ctx, nil), dir, argv, env, timeout, capBytes, input)
		}
		return RunResult{}, err
	}
	attached, attachErr := AttachProcTree(cmd.Process)
	treeMu.Lock()
	tree = attached
	treeMu.Unlock()
	watch := WatchMemory(cmd.Process.Pid, cmd.Cancel)
	leftErr := KillLeftovers(cmd.Process.Pid, marker)
	runErr := cmd.Wait()
	watch.Close()
	// A signal, also one of its own, ends a command before it can clean up.
	stopped := runCtx.Err() != nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() < 0
	treeErr := errors.Join(base.IgnoreClosed(attachErr), leftErr, tree.Close(), temp.Close(stopped))
	result := RunResult{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		Dropped:    stdout.Dropped || stderr.Dropped,
		TimedOut:   errors.Is(runCtx.Err(), context.DeadlineExceeded),
		Started:    true,
		ContextErr: runCtx.Err(),
	}
	if note := watch.Note(); note != "" {
		result.Stderr = strings.TrimLeft(result.Stderr+"\n"+note, "\n")
	}
	if runErr != nil {
		if exitError, ok := errors.AsType[*exec.ExitError](runErr); ok {
			result.Code = exitError.ExitCode()
		} else {
			return RunResult{}, errors.Join(runErr, treeErr)
		}
	}
	return result, treeErr
}

// KillGroup kills the process group of cmd, which must have been prepared by
// proctree.Prepare.
func KillCmdGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	return KillPIDGroup(cmd.Process.Pid)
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
