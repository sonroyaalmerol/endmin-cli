package lsp

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

type pipes struct {
	io.Reader
	io.Writer
	close func() error
}

func (p pipes) Close() error { return p.close() }

func Process(ctx context.Context, command Command) (io.ReadWriteCloser, error) {
	if len(command.Argv) == 0 {
		return nil, errors.New("lsp: no command to start")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	argv := process.FromEnvPath(command.Root, command.Argv, command.Env)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = command.Root, command.Env
	process.PrepareCmd(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Join(err, stdin.Close())
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	tree, err := process.AttachProcTree(cmd.Process)
	if err != nil {
		return nil, errors.Join(err, cmd.Process.Kill(), cmd.Wait())
	}
	closed := sync.OnceValue(func() error {
		killed := tree.Kill()
		if errors.Is(killed, os.ErrProcessDone) {
			killed = nil
		}
		err := cmd.Wait()
		if exit, exited := errors.AsType[*exec.ExitError](err); exited && exit != nil {
			err = nil
		}
		return errors.Join(killed, err, tree.Close())
	})
	return pipes{Reader: stdout, Writer: stdin, close: closed}, nil
}
