package process

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Piped is a started command that is talked to over its input and output.
type Piped struct {
	Stdin, Stdout *os.File
	Tree          *ProcTree
}

// StartPiped starts cmd as the root of its own process tree. On an error
// nothing is left running or open.
func StartPiped(cmd *exec.Cmd) (Piped, error) {
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return Piped{}, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return Piped{}, errors.Join(err, stdoutR.Close(), stdoutW.Close())
	}
	cmd.Stdin, cmd.Stdout = stdinR, stdoutW
	PrepareCmd(cmd)
	if err := cmd.Start(); err != nil {
		return Piped{}, errors.Join(err, stdoutR.Close(), stdoutW.Close(), stdinR.Close(), stdinW.Close())
	}
	err = errors.Join(stdoutW.Close(), stdinR.Close())
	var tree *ProcTree
	if err == nil {
		if tree, err = AttachProcTree(cmd.Process); errors.Is(err, os.ErrProcessDone) {
			err = nil
		}
	}
	if err != nil {
		return Piped{}, errors.Join(err, stdoutR.Close(), stdinW.Close(), base.IgnoreClosed(cmd.Process.Kill()), base.IgnoreClosed(cmd.Wait()))
	}
	return Piped{Stdin: stdinW, Stdout: stdoutR, Tree: tree}, nil
}

// WithEnv is env, or this process's own when it is empty, with overrides.
func WithEnv(env []string, overrides map[string]string) []string {
	env = slices.Clone(env)
	if len(env) == 0 {
		env = os.Environ()
	}
	for key, value := range overrides {
		env = append(env, key+"="+value)
	}
	return env
}

// Head keeps the first Limit bytes written to it, and takes the rest.
type Head struct {
	Limit int

	mu  sync.Mutex
	buf []byte
}

func (h *Head) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.buf = append(h.buf, p[:min(len(p), h.Limit-len(h.buf))]...)
	return len(p), nil
}

func (h *Head) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return string(h.buf)
}
