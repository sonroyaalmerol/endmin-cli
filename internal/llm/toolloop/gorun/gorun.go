package gorun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	_ "github.com/traefik/yaegi/v2/aot/all"
	"github.com/traefik/yaegi/v2/vm"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
)

const ChildCommand = "__endmin-yaegi"

type Request struct {
	Code     string   `json:"code"`
	Args     []string `json:"args,omitempty"`
	Stdin    string   `json:"stdin,omitempty"`
	ReadOnly bool     `json:"readOnly,omitempty"`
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
	if req.ReadOnly {
		ctx = sandbox.ReadOnly(ctx)
	}
	return process.RunCommandInput(ctx, dir, []string{exe, ChildCommand}, env, timeout, capBytes, payload)
}

func Main() {
	if len(os.Args) < 2 || os.Args[1] != ChildCommand {
		return
	}
	var req Request
	err := json.NewDecoder(os.Stdin).Decode(&req)
	if err == nil {
		err = Run(rootContext{}, req, os.Stdout, os.Stderr)
	}
	if err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(1)
	}
	os.Exit(0)
}

func Run(ctx context.Context, req Request, stdout, stderr io.Writer) (err error) {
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
	if req.ReadOnly {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		opts.Mounts = []vm.Mount{{Dir: cwd, ReadOnly: true}}
	}
	session, err := vm.NewSession(opts)
	if err != nil {
		return err
	}
	if _, err := session.Eval(ctx, code); err != nil {
		return err
	}
	_, err = session.Eval(ctx, "main()")
	return err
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
