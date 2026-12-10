package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	defaultBashTimeout = 2 * time.Minute
	maxBashTimeout     = 10 * time.Minute
	bashKillGrace      = 2 * time.Second
)

type bashArgs struct {
	Command   string `json:"command"`
	TimeoutMS int    `json:"timeoutMs,omitempty"`
}

func bashTool(w workspace) Tool {
	return Tool{
		ToolSpec: ToolSpec{
			Name:        BashToolName,
			Description: "Run a bash command in the workspace root. The whole process group is killed on timeout or cancellation, and the output is truncated to 64 KiB. The workflow store mount is not visible to bash.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["command"],"properties":{"command":{"type":"string"},"timeoutMs":{"type":"integer","minimum":1}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed bashArgs
			if err := decodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if strings.TrimSpace(parsed.Command) == "" {
				return "", errors.New("the command is empty")
			}
			return w.bash(ctx, parsed)
		},
	}
}

func (w workspace) bash(ctx context.Context, args bashArgs) (string, error) {
	timeout := defaultBashTimeout
	if args.TimeoutMS > 0 {
		timeout = time.Duration(args.TimeoutMS) * time.Millisecond
	}
	timeout = min(timeout, maxBashTimeout)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stdout := &capWriter{limit: maxToolTextBytes}
	stderr := &capWriter{limit: maxToolTextBytes}
	cmd := exec.CommandContext(runCtx, "bash", "-c", args.Command)
	cmd.Dir = w.root
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return killGroup(cmd)
	}
	cmd.WaitDelay = bashKillGrace
	runErr := cmd.Run()
	code := 0
	if runErr != nil {
		var exitError *exec.ExitError
		if errors.As(runErr, &exitError) {
			code = exitError.ExitCode()
		} else {
			return "", runErr
		}
	}
	return bashReport(stdout, stderr, code, runCtx.Err()), nil
}

func bashReport(stdout, stderr *capWriter, code int, ctxErr error) string {
	parts := make([]string, 0, 4)
	if out := strings.TrimRight(stdout.String(), "\n"); out != "" {
		parts = append(parts, out)
	}
	if errOut := strings.TrimRight(stderr.String(), "\n"); errOut != "" {
		parts = append(parts, "stderr:\n"+errOut)
	}
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		parts = append(parts, "command killed: timeout")
	} else if ctxErr != nil {
		parts = append(parts, "command killed: "+ctxErr.Error())
	}
	if stdout.dropped || stderr.dropped {
		parts = append(parts, "[output truncated at 64 KiB]")
	}
	parts = append(parts, fmt.Sprintf("exit code: %d", code))
	return strings.Join(parts, "\n")
}

func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

type capWriter struct {
	buf     bytes.Buffer
	limit   int
	dropped bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	total := len(p)
	room := w.limit - w.buf.Len()
	if room <= 0 {
		w.dropped = true
		return total, nil
	}
	if len(p) > room {
		p = p[:room]
		w.dropped = true
	}
	if _, err := w.buf.Write(p); err != nil {
		return 0, err
	}
	return total, nil
}

func (w *capWriter) String() string {
	return w.buf.String()
}
