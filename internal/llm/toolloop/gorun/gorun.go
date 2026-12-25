package gorun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	_ "github.com/traefik/yaegi/v2/aot/all"
	"github.com/traefik/yaegi/v2/vm"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
)

const ChildCommand = "__endmin-yaegi"

var ErrRootHoldsTemp = errors.New("a read-only root holds TMPDIR, so the script could not write temporary files. Name a narrower directory in roots")

var ErrWorkspaceHoldsTemp = errors.New("the workspace holds TMPDIR, so a read-only script could not write temporary files. Point TMPDIR outside the workspace")

type Request struct {
	Code     string     `json:"code"`
	Args     []string   `json:"args,omitempty"`
	Stdin    string     `json:"stdin,omitempty"`
	ReadOnly bool       `json:"readOnly,omitempty"`
	Roots    []string   `json:"roots,omitempty"`
	Call     Dispatcher `json:"-"`
	Clock    Clock      `json:"-"`
}

type rootContext struct{}

func (rootContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (rootContext) Done() <-chan struct{}       { return nil }
func (rootContext) Err() error                  { return nil }
func (rootContext) Value(any) any               { return nil }

func Exec(ctx context.Context, dir string, env []string, req Request, timeout time.Duration, capBytes int) (process.RunResult, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return process.RunResult{}, err
	}
	exe, err := os.Executable()
	if err != nil {
		return process.RunResult{}, err
	}
	if capBytes <= 0 {
		capBytes = process.DefaultCap
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	childCtx := runCtx
	if req.ReadOnly {
		childCtx = sandbox.ReadOnly(runCtx)
	}
	stdout := &process.CapWriter{Limit: capBytes}
	stderr := &process.CapWriter{Limit: capBytes}
	calls := make(chan []byte, 1)
	sink := &frameSink{stdout: stdout, stderr: stderr, calls: calls}
	var served sync.WaitGroup
	var serveErr error
	limit := &budget{}
	result, err := process.RunDuplex(childCtx, dir, []string{exe, ChildCommand}, env, capBytes, sink, func(stdin io.WriteCloser) {
		limit = startBudget(req.Clock, timeout, func() { cancel(context.DeadlineExceeded) })
		served.Go(func() {
			serveErr = serveHost(runCtx, stdin, payload, calls, req.Call, limit)
		})
	})
	cause := context.Cause(runCtx)
	cancel(nil)
	close(calls)
	served.Wait()
	limit.stop()
	if err := errors.Join(err, serveErr); err != nil {
		return process.RunResult{}, err
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		result.TimedOut, result.ContextErr = true, cause
	}
	if err := appendStderr(stderr, result.Stderr); err != nil {
		return process.RunResult{}, err
	}
	result.Stdout = stdout.String()
	result.Stderr = stderr.String()
	result.Dropped = result.Dropped || stdout.Dropped || stderr.Dropped
	return result, nil
}

func appendStderr(stderr *process.CapWriter, more string) error {
	if more == "" {
		return nil
	}
	if text := stderr.String(); text != "" && !strings.HasSuffix(text, "\n") {
		more = "\n" + more
	}
	_, err := io.WriteString(stderr, more)
	return err
}

func Main() {
	if len(os.Args) < 2 || os.Args[1] != ChildCommand {
		return
	}
	failed, err := child(os.Stdin, os.Stdout)
	if err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(1)
	}
	if failed {
		os.Exit(1)
	}
	os.Exit(0)
}

func child(in io.Reader, out io.Writer) (failed bool, err error) {
	replies := &frameReader{r: in}
	payload, err := replies.next(frameRequest)
	if err != nil {
		return false, err
	}
	var req Request
	if err := json.Unmarshal(payload, &req); err != nil {
		return false, err
	}
	frames := &frameWriter{w: out}
	stdout, closeStdout, err := framed(frames, frameStdout)
	if err != nil {
		return false, err
	}
	defer base.JoinErr(&err, closeStdout)
	stderr, closeStderr, err := framed(frames, frameStderr)
	if err != nil {
		return false, err
	}
	defer base.JoinErr(&err, closeStderr)
	oldStdout, oldStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdout, stderr
	defer func() { os.Stdout, os.Stderr = oldStdout, oldStderr }()
	runErr := interpret(rootContext{}, req, stdout, stderr, &hostCaller{frames: frames, replies: replies})
	if runErr == nil {
		return false, nil
	}
	_, err = fmt.Fprintln(stderr, runErr)
	return true, err
}

func framed(frames *frameWriter, kind frameKind) (*os.File, func() error, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	var wg sync.WaitGroup
	var pumpErr error
	wg.Go(func() {
		pumpErr = errors.Join(pump(frames, kind, reader), reader.Close())
	})
	return writer, func() error {
		closeErr := base.IgnoreClosed(writer.Close())
		wg.Wait()
		return errors.Join(closeErr, pumpErr)
	}, nil
}

func interpret(ctx context.Context, req Request, stdout, stderr io.Writer, host *hostCaller) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	code, err := program(req.Code)
	if err != nil {
		return err
	}
	restoreStdin, err := swapStdin(req.Stdin)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, restoreStdin)
	restoreArgs := swapArgs(req.Args)
	defer restoreArgs()
	opts := vm.Options{
		AOT:              true,
		StaleAOTFallback: true,
		Cancel:           true,
		Stdout:           stdout,
		Stderr:           stderr,
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	temp, restoreTemp, err := scriptTemp(cwd, req)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, restoreTemp)
	opts.Mounts = mounts(cwd, temp, req)
	session, err := vm.NewSession(opts)
	if err != nil {
		return err
	}
	closeStdio, err := bindHost(ctx, session, host)
	if err != nil {
		if closeStdio != nil {
			err = errors.Join(err, closeStdio())
		}
		return err
	}
	defer base.JoinErr(&err, closeStdio)
	if _, err := session.Eval(ctx, code); err != nil {
		return err
	}
	_, err = session.Eval(ctx, "main()")
	return err
}

func mounts(workspace, temp string, req Request) []vm.Mount {
	dirs := append([]string{workspace}, req.Roots...)
	slices.SortStableFunc(dirs, func(a, b string) int { return len(a) - len(b) })
	var out []vm.Mount
	mounted := func(dir string) bool {
		return slices.ContainsFunc(out, func(m vm.Mount) bool { return overlap(m.Dir, dir) })
	}
	for _, dir := range dirs {
		if !mounted(dir) {
			out = append(out, vm.Mount{Dir: dir, ReadOnly: req.ReadOnly})
		}
	}
	if !mounted(temp) {
		out = append(out, vm.Mount{Dir: temp})
	}
	return out
}

func overlap(a, b string) bool {
	return holds(a, b) || holds(b, a)
}

func holds(dir, path string) bool {
	return fspath.Within(fspath.ResolveLenient(dir), fspath.ResolveLenient(path))
}

func scriptTemp(workspace string, req Request) (string, func() error, error) {
	temp := os.TempDir()
	if req.ReadOnly && holds(workspace, temp) {
		return "", nil, ErrWorkspaceHoldsTemp
	}
	if req.ReadOnly && slices.ContainsFunc(req.Roots, func(root string) bool { return holds(root, temp) }) {
		return "", nil, ErrRootHoldsTemp
	}
	below := func(dir string) bool { return holds(temp, dir) && !holds(dir, temp) }
	if !below(workspace) && !slices.ContainsFunc(req.Roots, below) {
		return temp, func() error { return nil }, nil
	}
	own, err := os.MkdirTemp(temp, "script-")
	if err != nil {
		return "", nil, err
	}
	remove := func() error { return os.RemoveAll(own) }
	for _, name := range scratch.TempEnv {
		if err := os.Setenv(name, own); err != nil {
			return "", nil, errors.Join(err, remove())
		}
	}
	return own, remove, nil
}

func swapStdin(input string) (func() error, error) {
	old := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	os.Stdin = reader
	var writeErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := io.WriteString(writer, input); err != nil && !isBrokenPipe(err) {
			writeErr = base.IgnoreClosed(err)
		}
		if err := writer.Close(); err != nil {
			writeErr = errors.Join(writeErr, base.IgnoreClosed(err))
		}
	}()
	return func() error {
		os.Stdin = old
		closeErr := base.IgnoreClosed(reader.Close())
		wg.Wait()
		return errors.Join(writeErr, closeErr)
	}, nil
}

func swapArgs(args []string) func() {
	old := os.Args
	next := make([]string, 0, len(args)+1)
	next = append(next, "main.go")
	next = append(next, args...)
	os.Args = next
	return func() { os.Args = old }
}
