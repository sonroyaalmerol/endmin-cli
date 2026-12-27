package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

func runShell(t *testing.T, script, stdin string, options ...interp.RunnerOption) (string, string, error) {
	t.Helper()
	program, err := syntax.NewParser().Parse(strings.NewReader(script), "")
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	runner, err := interp.New(append(options, interp.StdIO(strings.NewReader(stdin), &stdout, &stderr))...)
	if err != nil {
		t.Fatal(err)
	}
	err = runner.Run(t.Context(), program)
	return stdout.String(), stderr.String(), err
}

func TestMinimalPathFindsSystemCommands(t *testing.T) {
	stdout, stderr, err := runShell(t, Sh.script(nil, "", "echo \":$PATH:\""), "", interp.Env(expand.ListEnviron("PATH=/missing")))
	if err != nil || !strings.Contains(stdout, ":/usr/bin:") || !strings.Contains(stdout, ":/bin:") {
		t.Fatalf("PATH = %q (stderr %q, %v), want /usr/bin and /bin added for system commands", stdout, stderr, err)
	}
}

func TestSFTPServerFromSSHDConfig(t *testing.T) {
	const server = "/fake/sftp-server"
	access := func(ctx context.Context, path string, mode interp.AccessMode) error {
		if mode != interp.AccessExec {
			return interp.DefaultAccessHandler()(ctx, path, mode)
		}
		if !strings.HasSuffix(filepath.ToSlash(path), server) {
			return os.ErrPermission
		}
		return nil
	}
	serve := func(interp.ExecHandlerFunc) interp.ExecHandlerFunc {
		return func(ctx context.Context, args []string) error {
			if !slices.Equal(args, []string{"env", server}) && !slices.Equal(args, []string{server}) {
				return fmt.Errorf("unexpected command %q", args)
			}
			handler := interp.HandlerCtx(ctx)
			_, err := io.Copy(handler.Stdout, handler.Stdin)
			return err
		}
	}
	config := filepath.Join(t.TempDir(), "sshd_config")
	const missing = "no sftp-server is installed\n"
	for _, tc := range []struct {
		entry, stdout, stderr string
		err                   error
	}{
		{"# Subsystem sftp /missing\nsubsystem sftp " + server + " -f AUTH", "protocol data", "", nil},
		{"Subsystem sftp internal-sftp", "", missing, interp.ExitStatus(127)},
		{"Subsystem sftp /bin/sh", "", missing, interp.ExitStatus(127)},
		{"Subsystem other " + server, "", missing, interp.ExitStatus(127)},
		{"Subsystem sftp " + server + ";exit", "", missing, interp.ExitStatus(127)},
	} {
		if err := os.WriteFile(config, []byte(tc.entry+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runShell(t, sftpScript("env", "/missing", config), "protocol data", interp.AccessHandler(access), interp.ExecHandlers(serve))
		if !errors.Is(err, tc.err) || stdout != tc.stdout || stderr != tc.stderr {
			t.Errorf("config %q: stdout %q, stderr %q, error %v; want %q, %q, %v", tc.entry, stdout, stderr, err, tc.stdout, tc.stderr, tc.err)
		}
	}
}
