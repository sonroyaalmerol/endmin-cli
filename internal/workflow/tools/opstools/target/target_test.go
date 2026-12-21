package target_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/target"
)

func TestReadFileRefusesCredentialPath(t *testing.T) {
	host := &targets.Host{}
	runner := target.Runner{Exec: targets.Executor(host, targets.NewVault(nil))}
	for _, path := range []string{"/home/deploy/.ssh/id_rsa", "/root/.aws/credentials"} {
		_, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, path, 1024)
		if err == nil || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("ReadFile(%q) error = %v, want a credential refusal", path, err)
		}
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for a credential path: %v", host.Commands())
	}
}

func TestReadFileRejectsEmptyPath(t *testing.T) {
	runner := target.Runner{}
	_, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "  ", 1024)
	if err == nil || !strings.Contains(err.Error(), "file path") {
		t.Fatalf("ReadFile error = %v, want a missing path error", err)
	}
}

func TestReadFileReadsWithHeadOnPOSIX(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: "key: value\n"}
	}}
	runner := target.Runner{Exec: targets.Executor(host, targets.NewVault(nil))}
	text, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "/etc/app/config.yaml", 4096)
	if err != nil || text != "key: value\n" {
		t.Fatalf("ReadFile = %q, %v", text, err)
	}
	if !host.Ran(`head -c 4097 -- '/etc/app/config.yaml'`) {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestReadFileReadsRawOnPowerShell(t *testing.T) {
	host := &targets.Host{
		Facts: "os=windows\narch=amd64\nuser=admin\nrelease=Windows Server 2022\nsudo=\ntools=\n",
		Respond: func(string) command.Result {
			return command.Result{Stdout: "{\"a\":1}"}
		},
	}
	exec := targets.Executor(host, targets.NewVault(nil))
	exec.LocalOS = "windows"
	runner := target.Runner{Exec: exec}
	text, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.PowerShell}, `C:\ProgramData\app\config.json`, 4096)
	if err != nil || text != "{\"a\":1}" {
		t.Fatalf("ReadFile = %q, %v", text, err)
	}
	if !host.Ran(`[System.IO.File]::OpenRead($p)`) || !host.Ran(`(Resolve-Path -LiteralPath 'C:\ProgramData\app\config.json' -ErrorAction Stop).ProviderPath`) {
		t.Fatalf("commands = %v", host.Commands())
	}
	if host.Ran(`Get-Content -Raw`) {
		t.Fatalf("commands = %v, want a capped byte read without Get-Content -Raw", host.Commands())
	}
}

func TestReadFileCapsPowerShellReadAtLimit(t *testing.T) {
	host := &targets.Host{
		Facts:   "os=windows\narch=amd64\nuser=admin\nrelease=Windows Server 2022\nsudo=\ntools=\n",
		Respond: func(string) command.Result { return command.Result{Stdout: "{}"} },
	}
	exec := targets.Executor(host, targets.NewVault(nil))
	exec.LocalOS = "windows"
	runner := target.Runner{Exec: exec}
	if _, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.PowerShell}, `C:\app\config.json`, 2048); err != nil {
		t.Fatal(err)
	}
	if !host.Ran(`[byte[]]::new(2049)`) {
		t.Fatalf("commands = %v, want a read buffer of 2049 bytes", host.Commands())
	}
}

func TestReadFileAcceptsFileAtLimit(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: "abcd"}
	}}
	runner := target.Runner{Exec: targets.Executor(host, targets.NewVault(nil))}
	text, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "/etc/app/config.json", 4)
	if err != nil || text != "abcd" {
		t.Fatalf("ReadFile = %q, %v, want the full four byte file", text, err)
	}
}

func TestReadFileReportsTruncatedFile(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: "abcde"}
	}}
	runner := target.Runner{Exec: targets.Executor(host, targets.NewVault(nil))}
	_, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "/etc/app/config.json", 4)
	if !errors.Is(err, target.ErrTruncated) {
		t.Fatalf("ReadFile error = %v, want ErrTruncated", err)
	}
}

func TestReadFileDefaultsByteLimit(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result { return command.Result{Stdout: "{}"} }}
	runner := target.Runner{Exec: targets.Executor(host, targets.NewVault(nil))}
	if _, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "/etc/app/config.json", 0); err != nil {
		t.Fatal(err)
	}
	if !host.Ran(`head -c 1048577 -- '/etc/app/config.json'`) {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestReadFileCapsByteLimit(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result { return command.Result{Stdout: "{}"} }}
	runner := target.Runner{Exec: targets.Executor(host, targets.NewVault(nil))}
	if _, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "/etc/app/config.json", 1<<30); err != nil {
		t.Fatal(err)
	}
	if !host.Ran(`head -c 4194305 -- '/etc/app/config.json'`) {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestReadFileReportsTimeout(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result { return command.Result{Killed: true} }}
	runner := target.Runner{Exec: targets.Executor(host, targets.NewVault(nil))}
	_, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "/etc/app/config.json", 1024)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("ReadFile error = %v, want a timeout", err)
	}
}

func TestReadFileReportsCommandFailure(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Code: 1, Stderr: "head: cannot open '/missing'"}
	}}
	runner := target.Runner{Exec: targets.Executor(host, targets.NewVault(nil))}
	_, err := runner.ReadFile(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "/missing", 1024)
	if err == nil || !strings.Contains(err.Error(), "cannot open") {
		t.Fatalf("ReadFile error = %v, want the head failure", err)
	}
}

func TestReadCommandRefusesWhenCheckFails(t *testing.T) {
	host := &targets.Host{}
	runner := target.Runner{
		Exec: targets.Executor(host, targets.NewVault(nil)),
		Check: func(remote.Dialect, string) error {
			return errors.New("write refused")
		},
	}
	_, err := runner.ReadCommand(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "rm -rf /tmp/x", time.Second)
	if err == nil || !strings.Contains(err.Error(), "write refused") {
		t.Fatalf("ReadCommand error = %v, want the check error", err)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran after a refused check: %v", host.Commands())
	}
}

func TestReadCommandFailsClosedWithoutCheck(t *testing.T) {
	runner := target.Runner{}
	_, err := runner.ReadCommand(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "ls", time.Second)
	if err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("ReadCommand error = %v, want a missing check error", err)
	}
}

func TestReadSourceReturnsContextErrorWhenResolveFailsAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runner := target.Runner{Resolve: func(context.Context, string) (remote.Target, remote.Profile, string, error) {
		return remote.Target{}, remote.Profile{}, "", errors.New("cannot reach host")
	}}
	_, _, err := runner.ReadSource(ctx, "missing", "/etc/app.json", "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadSource error = %v, want context.Canceled", err)
	}
}

func TestReadSourceReturnsContextErrorWhenFileReadFailsAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runner := target.Runner{
		Resolve: func(context.Context, string) (remote.Target, remote.Profile, string, error) {
			return remote.Target{}, remote.Profile{Dialect: remote.Sh}, "", nil
		},
	}
	_, _, err := runner.ReadSource(ctx, "local", "/home/deploy/.ssh/id_rsa", "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadSource error = %v, want context.Canceled", err)
	}
}

func TestReadSourceReturnsContextErrorWhenCommandCheckFailsAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runner := target.Runner{
		Resolve: func(context.Context, string) (remote.Target, remote.Profile, string, error) {
			return remote.Target{}, remote.Profile{Dialect: remote.Sh}, "", nil
		},
		Check: func(remote.Dialect, string) error {
			return errors.New("write refused")
		},
	}
	_, _, err := runner.ReadSource(ctx, "local", "", "rm -rf /tmp/x")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadSource error = %v, want context.Canceled", err)
	}
}

func TestReadCommandRunsAfterCheckPasses(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result { return command.Result{Stdout: "ok"} }}
	var gotDialect remote.Dialect
	var gotCommand string
	runner := target.Runner{
		Exec: targets.Executor(host, targets.NewVault(nil)),
		Check: func(dialect remote.Dialect, command string) error {
			gotDialect, gotCommand = dialect, command
			return nil
		},
	}
	result, err := runner.ReadCommand(t.Context(), remote.Target{}, remote.Profile{Dialect: remote.Sh}, "uptime", 5*time.Second)
	if err != nil || result.Stdout != "ok" {
		t.Fatalf("ReadCommand = %+v, %v", result, err)
	}
	if gotDialect != remote.Sh || gotCommand != "uptime" {
		t.Fatalf("Check got dialect %q and command %q", gotDialect, gotCommand)
	}
}
