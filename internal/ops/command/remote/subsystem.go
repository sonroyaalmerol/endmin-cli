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

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

// Stream is a running ssh subsystem: what goes to it and what comes back.
type Stream struct {
	In  io.WriteCloser
	Out io.Reader
	cmd *exec.Cmd
	err *process.CapWriter
}

// Close ends the subsystem and waits for ssh.
func (s *Stream) Close() error {
	closeErr := s.In.Close()
	if err := s.cmd.Wait(); err != nil && !strings.Contains(err.Error(), "signal: killed") {
		return errors.Join(closeErr, fmt.Errorf("ssh: %w: %s", err, strings.TrimSpace(s.err.Buf.String())))
	}
	return nil
}

// sftpServers are where systems keep the SFTP server.
const sftpServers = "/usr/lib/openssh/sftp-server /usr/libexec/openssh/sftp-server /usr/lib/ssh/sftp-server /usr/libexec/sftp-server /usr/lib/sftp-server /usr/local/libexec/sftp-server /usr/sbin/sftp-server"

// SFTP starts an SFTP server on target, this machine or an ssh host, and
// connects to it. Elevated runs it through sudo, so that it reads and writes
// what only root may; sudo's password, when it needs one, is the one Run uses
// and goes ahead of the protocol. The host key and ssh's password are settled
// first as for Run, so ssh never asks a person.
func (e *Executor) SFTP(ctx context.Context, target Target, elevated bool) (*Stream, error) {
	profile, err := e.Profile(ctx, target)
	if err != nil {
		return nil, err
	}
	// Windows has no sudo: an administrator's login reaches everything.
	if !elevated || profile.Sudo == SudoRoot || profile.Dialect == PowerShell {
		if target.Host == "" {
			return nil, errors.New("remote: this machine's files need no SFTP unless they are root's")
		}
		name, args, env := e.sshCommand(target, "sftp")
		return e.stream(ctx, name, slices.Insert(args, slices.Index(args, "--"), "-s"), env, "")
	}
	password := ""
	sudo := "sudo -n"
	switch profile.Sudo {
	case SudoNone, "":
		return nil, fmt.Errorf("remote: %s has no sudo for %s, so its system files cannot be read", target, profile.User)
	case SudoPassword:
		if password, err = e.sudoPassword(ctx, target, profile); err != nil {
			return nil, err
		}
		// -k makes sudo read the password even when it remembers one, so
		// that the password never reaches the server instead.
		sudo = "sudo -k -S -p ''"
	}
	script := sftpScript(sudo, sftpServers, "/etc/ssh/sshd_config")
	feed := ""
	if password != "" {
		feed = password + "\n"
	}
	if target.Host == "" {
		return e.stream(ctx, "sh", []string{"-c", script}, nil, feed)
	}
	name, args, env := e.sshCommand(target, "sh -c "+shellQuote(script))
	return e.stream(ctx, name, args, env, feed)
}

func sftpScript(sudo, servers, config string) string {
	return shPath + `for s in ` + servers + `; do
	[ -x "$s" ] && exec ` + sudo + ` "$s"
done
config=` + shellQuote(config) + `
server=
if [ -r "$config" ]; then
	while read -r key name program options; do
		case "$key" in
			[Ss][Uu][Bb][Ss][Yy][Ss][Tt][Ee][Mm])
				if [ "$name" = sftp ]; then
					case "$program" in /*/sftp-server) server=$program ;; esac
					break
				fi ;;
		esac
	done < "$config"
	[ -n "$server" ] && [ -x "$server" ] && exec ` + sudo + ` "$server"
fi
echo 'no sftp-server is installed' >&2; exit 127`
}

// stream starts a program whose input and output carry a protocol; feed goes
// ahead of it.
func (e *Executor) stream(ctx context.Context, name string, args, env []string, feed string) (*Stream, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	process.PrepareCmd(cmd)
	cmd.Cancel = func() error { return process.KillCmdGroup(cmd) }
	stream := &Stream{cmd: cmd, err: &process.CapWriter{Limit: 4096}}
	cmd.Stderr = stream.err
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Join(err, in.Close())
	}
	stream.In, stream.Out = in, out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if feed != "" {
		if _, err := io.WriteString(in, feed); err != nil {
			return nil, errors.Join(err, stream.Close())
		}
	}
	return stream, nil
}
