package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Stream is a running ssh subsystem: what goes to it and what comes back.
type Stream struct {
	In  io.WriteCloser
	Out io.Reader
	cmd *exec.Cmd
	err *base.CapWriter
}

// Close ends the subsystem and waits for ssh.
func (s *Stream) Close() error {
	closeErr := s.In.Close()
	if err := s.cmd.Wait(); err != nil && !strings.Contains(err.Error(), "signal: killed") {
		return errors.Join(closeErr, fmt.Errorf("ssh: %w: %s", err, strings.TrimSpace(s.err.Buf.String())))
	}
	return nil
}

// Subsystem starts an ssh subsystem, such as sftp, on target. The host key
// and the password are settled first as for Run, so ssh never asks a person.
func (e *Executor) Subsystem(ctx context.Context, target Target, subsystem string) (*Stream, error) {
	if target.Host == "" {
		return nil, errors.New("remote: a subsystem needs an ssh host")
	}
	if _, err := e.Profile(ctx, target); err != nil {
		return nil, err
	}
	name, args, env := e.sshCommand(target, subsystem)
	args = slices.Insert(args, slices.Index(args, "--"), "-s")
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	base.PrepareCmd(cmd)
	cmd.Cancel = func() error { return base.KillCmdGroup(cmd) }
	stream := &Stream{cmd: cmd, err: &base.CapWriter{Limit: 4096}}
	cmd.Stderr = stream.err
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stream.In, stream.Out = in, out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return stream, nil
}
