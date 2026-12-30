package inspect_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/inspect"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/target"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	linuxNoSystemd = "os=linux\narch=x86_64\nuser=deploy\nrelease=Alpine 3.20\nsudo=root\ntools=service \n"
	freebsdFacts   = "os=freebsd\narch=amd64\nuser=root\nrelease=FreeBSD 14.0\nsudo=root\ntools=service \n"
	darwinFacts    = "os=darwin\narch=arm64\nuser=me\nrelease=macOS 15\nsudo=root\ntools= \n"
	windowsFacts   = "os=windows\narch=amd64\nuser=admin\nrelease=Windows Server 2022\nsudo=\ntools=\n"
	statusOutput   = "● nginx.service - active"
)

func toolOver(host *targets.Host) toolkit.Tool {
	return toolWith(targets.Executor(host, targets.NewVault(nil)))
}

func windowsTool(host *targets.Host) toolkit.Tool {
	exec := targets.Executor(host, targets.NewVault(nil))
	exec.LocalOS = "windows"
	return toolWith(exec)
}

func toolWith(exec *remote.Executor) toolkit.Tool {
	runner := target.Runner{
		Exec: exec,
		Resolve: func(ctx context.Context, name string) (remote.Target, remote.Profile, string, error) {
			parsed, err := remote.ParseTarget(name)
			if err != nil {
				return remote.Target{}, remote.Profile{}, "", err
			}
			hostInfo, err := exec.Profile(ctx, parsed)
			if err != nil {
				return remote.Target{}, remote.Profile{}, "", err
			}
			return parsed, hostInfo, "Target " + hostInfo.Summary() + "\n\n", nil
		},
		Check: func(dialect remote.Dialect, command string) error {
			return shell.ReadOnly(shell.Dialect(dialect), command)
		},
	}
	return inspect.Tool(runner)
}

func okHost(facts string) *targets.Host {
	return &targets.Host{Facts: facts, Respond: func(string) command.Result {
		return command.Result{Stdout: statusOutput}
	}}
}

func call(t *testing.T, tool toolkit.Tool, params string) adapter.ToolResult {
	t.Helper()
	result, err := tool.Run(t.Context(), json.RawMessage(params), nil)
	must.OK(t, err)
	return result
}

func TestInspectLinuxServiceUsesSystemctl(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"service","name":"nginx","lines":20}`)
	if result.IsError || !strings.HasSuffix(result.Text, statusOutput) || !strings.Contains(result.Text, "Target local") {
		t.Fatalf("result = %+v, want status output after the target summary", result)
	}
	if !host.Ran("systemctl status 'nginx' -n 20 --no-pager") {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestInspectLinuxServiceFallsBackToService(t *testing.T) {
	host := okHost(linuxNoSystemd)
	result := call(t, toolOver(host), `{"target":"local","kind":"service","name":"nginx"}`)
	if result.IsError {
		t.Fatalf("result = %+v", result)
	}
	if !host.Ran("service 'nginx' status") {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestInspectLinuxServicesFiltersByState(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	tool := toolOver(host)
	for _, tc := range []struct {
		params string
		want   string
	}{
		{`{"target":"local","kind":"services"}`, "systemctl list-units --type=service --all --no-pager"},
		{`{"target":"local","kind":"services","state":"failed"}`, "systemctl list-units --type=service --state=failed --no-pager"},
		{`{"target":"local","kind":"services","state":"running"}`, "systemctl list-units --type=service --state=running --no-pager"},
	} {
		result := call(t, tool, tc.params)
		if result.IsError || !host.Ran(tc.want) {
			t.Fatalf("result = %+v, commands = %v, want %q", result, host.Commands(), tc.want)
		}
	}
}

func TestInspectLinuxServicesFallBackToServiceStatusAll(t *testing.T) {
	host := okHost(linuxNoSystemd)
	result := call(t, toolOver(host), `{"target":"local","kind":"services"}`)
	if result.IsError || !host.Ran("service --status-all") {
		t.Fatalf("result = %+v, commands = %v, want service --status-all", result, host.Commands())
	}
	if err := shell.ReadOnly(shell.Sh, "service --status-all"); err != nil {
		t.Fatalf("shell.ReadOnly rejected service --status-all: %v", err)
	}
}

func TestInspectLinuxLogsUsesJournalctlWithFilters(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","name":"nginx","level":"error","since":"10m","lines":30}`)
	if result.IsError {
		t.Fatalf("result = %+v", result)
	}
	want := "journalctl -n 30 --no-pager -u 'nginx' --since '-600s' -p err"
	if !host.Ran(want) {
		t.Fatalf("commands = %v, want %q", host.Commands(), want)
	}
}

func TestInspectLinuxLogsDefaultsToFiftyLines(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"logs"}`)
	if result.IsError || !host.Ran("journalctl -n 50 --no-pager") {
		t.Fatalf("result = %+v, commands = %v", result, host.Commands())
	}
}

func TestInspectLinuxLogsMapsLevelsToJournalPriorities(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	tool := toolOver(host)
	for level, priority := range map[string]string{"error": "err", "warning": "warning", "info": "info"} {
		result := call(t, tool, `{"target":"local","kind":"logs","level":"`+level+`"}`)
		if result.IsError || !host.Ran("-p "+priority) {
			t.Fatalf("result = %+v, commands = %v, want priority %q", result, host.Commands(), priority)
		}
	}
}

func TestInspectLinuxLogsAcceptsRFC3339Since(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","since":"2026-01-02T15:04:05Z"}`)
	if result.IsError || !host.Ran("--since '2026-01-02T15:04:05Z'") {
		t.Fatalf("result = %+v, commands = %v", result, host.Commands())
	}
}

func TestInspectLinuxLogsFallBackToSyslog(t *testing.T) {
	host := okHost(linuxNoSystemd)
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","name":"nginx","level":"warning","lines":25}`)
	if result.IsError {
		t.Fatalf("result = %+v", result)
	}
	want := "grep -iE 'warning|warn' '/var/log/syslog' | grep -i 'nginx' | tail -n 25"
	if !host.Ran(want) {
		t.Fatalf("commands = %v, want %q", host.Commands(), want)
	}
}

func TestInspectRejectsSinceOnPlainLogFiles(t *testing.T) {
	for name, facts := range map[string]string{"linux": linuxNoSystemd, "bsd": freebsdFacts} {
		host := &targets.Host{Facts: facts}
		result := call(t, toolOver(host), `{"target":"local","kind":"logs","since":"10m"}`)
		if !result.IsError || !strings.Contains(result.Text, "since") {
			t.Fatalf("%s result = %+v, want a since error", name, result)
		}
		if len(host.Commands()) != 0 {
			t.Fatalf("%s commands ran: %v", name, host.Commands())
		}
	}
}

func TestInspectBSDCommands(t *testing.T) {
	host := okHost(freebsdFacts)
	tool := toolOver(host)
	service := call(t, tool, `{"target":"local","kind":"service","name":"sshd"}`)
	if service.IsError || !host.Ran("service 'sshd' status") {
		t.Fatalf("service result = %+v, commands = %v", service, host.Commands())
	}
	services := call(t, tool, `{"target":"local","kind":"services"}`)
	if services.IsError || !host.Ran("service -l") {
		t.Fatalf("services result = %+v, commands = %v", services, host.Commands())
	}
	logs := call(t, tool, `{"target":"local","kind":"logs","lines":40}`)
	if logs.IsError || !host.Ran("tail -n 40 '/var/log/messages'") {
		t.Fatalf("logs result = %+v, commands = %v", logs, host.Commands())
	}
}

func TestInspectDarwinServiceUsesLaunchctl(t *testing.T) {
	host := okHost(darwinFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"service","name":"com.example.app"}`)
	if result.IsError || !host.Ran("launchctl list 'com.example.app'") {
		t.Fatalf("result = %+v, commands = %v", result, host.Commands())
	}
}

func TestInspectDarwinServicesFiltersByState(t *testing.T) {
	host := okHost(darwinFacts)
	tool := toolOver(host)
	for _, tc := range []struct {
		params string
		want   string
	}{
		{`{"target":"local","kind":"services"}`, "launchctl list"},
		{`{"target":"local","kind":"services","state":"running"}`, `launchctl list | awk 'NR > 1 && $1 != "-"'`},
		{`{"target":"local","kind":"services","state":"failed"}`, `launchctl list | awk 'NR > 1 && $2 != "0"'`},
	} {
		result := call(t, tool, tc.params)
		if result.IsError || !host.Ran(tc.want) {
			t.Fatalf("result = %+v, commands = %v, want %q", result, host.Commands(), tc.want)
		}
	}
}

func TestInspectDarwinLogsUsesLogShow(t *testing.T) {
	host := okHost(darwinFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","name":"nginx","level":"error","since":"10m","lines":20}`)
	if result.IsError {
		t.Fatalf("result = %+v", result)
	}
	want := `log show --style compact --last '10m' --predicate 'process == "nginx" AND (messageType == error OR messageType == fault)' | tail -n 20`
	if !host.Ran(want) {
		t.Fatalf("commands = %v, want %q", host.Commands(), want)
	}
}

func TestInspectDarwinLogsErrorMatchesFaultWithoutName(t *testing.T) {
	host := okHost(darwinFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","level":"error","lines":10}`)
	want := `log show --style compact --last '1h' --predicate '(messageType == error OR messageType == fault)' | tail -n 10`
	if result.IsError || !host.Ran(want) {
		t.Fatalf("result = %+v, commands = %v, want %q", result, host.Commands(), want)
	}
}

func TestInspectDarwinLogsHandlesWarningAndInfo(t *testing.T) {
	host := okHost(darwinFacts)
	tool := toolOver(host)
	warning := call(t, tool, `{"target":"local","kind":"logs","level":"warning","lines":10}`)
	if warning.IsError || !host.Ran("log show --style compact --last '1h' | grep -i warn | tail -n 10") {
		t.Fatalf("warning result = %+v, commands = %v", warning, host.Commands())
	}
	info := call(t, tool, `{"target":"local","kind":"logs","level":"info","since":"1h","lines":10}`)
	if info.IsError || !host.Ran("log show --style compact --info --last '1h' | tail -n 10") {
		t.Fatalf("info result = %+v, commands = %v", info, host.Commands())
	}
}

func TestInspectDarwinLogsAcceptsRFC3339Since(t *testing.T) {
	host := okHost(darwinFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","since":"2026-01-02T15:04:05Z"}`)
	if result.IsError || !host.Ran("--start '2026-01-02T15:04:05Z'") {
		t.Fatalf("result = %+v, commands = %v", result, host.Commands())
	}
}

func TestInspectWindowsServiceQuotesTheName(t *testing.T) {
	host := okHost(windowsFacts)
	result := call(t, windowsTool(host), `{"target":"local","kind":"service","name":"MSSQL$SQLEXPRESS"}`)
	if result.IsError || !host.Ran("Get-Service -Name 'MSSQL$SQLEXPRESS' | Format-List Name,DisplayName,Status,StartType") {
		t.Fatalf("result = %+v, commands = %v", result, host.Commands())
	}
}

func TestInspectWindowsServicesFiltersByState(t *testing.T) {
	host := okHost(windowsFacts)
	tool := windowsTool(host)
	for _, tc := range []struct {
		params string
		want   string
	}{
		{`{"target":"local","kind":"services"}`, "Get-Service | Sort-Object Name | Format-Table Name,Status,StartType"},
		{`{"target":"local","kind":"services","state":"running"}`, "Get-Service | Where-Object Status -eq 'Running' | Sort-Object Name | Format-Table Name,Status,StartType"},
		{`{"target":"local","kind":"services","state":"failed"}`, "Get-Service | Where-Object StartType -eq 'Automatic' | Where-Object Status -ne 'Running' | Sort-Object Name | Format-Table Name,Status,StartType"},
	} {
		result := call(t, tool, tc.params)
		if result.IsError || !host.Ran(tc.want) {
			t.Fatalf("result = %+v, commands = %v, want %q", result, host.Commands(), tc.want)
		}
	}
}

func TestInspectWindowsLogsWithoutFilters(t *testing.T) {
	host := okHost(windowsFacts)
	result := call(t, windowsTool(host), `{"target":"local","kind":"logs"}`)
	if result.IsError || !host.Ran("Get-WinEvent -LogName 'System' -MaxEvents 50") {
		t.Fatalf("result = %+v, commands = %v", result, host.Commands())
	}
}

func TestInspectWindowsLogsWithFilters(t *testing.T) {
	host := okHost(windowsFacts)
	result := call(t, windowsTool(host), `{"target":"local","kind":"logs","name":"nginx","level":"error","since":"10m","lines":30}`)
	if result.IsError {
		t.Fatalf("result = %+v", result)
	}
	want := `Get-WinEvent -FilterHashtable @{LogName='System'; ProviderName='nginx'; Level=2; StartTime=(Get-Date).AddSeconds(-600)} -MaxEvents 30`
	if !host.Ran(want) {
		t.Fatalf("commands = %v, want %q", host.Commands(), want)
	}
}

func TestInspectWindowsLogsAcceptsRFC3339Since(t *testing.T) {
	host := okHost(windowsFacts)
	result := call(t, windowsTool(host), `{"target":"local","kind":"logs","since":"2026-01-02T15:04:05Z"}`)
	if result.IsError || !host.Ran("StartTime=(Get-Date '2026-01-02T15:04:05Z')") {
		t.Fatalf("result = %+v, commands = %v", result, host.Commands())
	}
}

func TestInspectWindowsLogsUsesCustomEventLog(t *testing.T) {
	host := okHost(windowsFacts)
	result := call(t, windowsTool(host), `{"target":"local","kind":"logs","log":"Application"}`)
	if result.IsError || !host.Ran("Get-WinEvent -LogName 'Application' -MaxEvents 50") {
		t.Fatalf("result = %+v, commands = %v, want Application log", result, host.Commands())
	}
}

func TestInspectWindowsLogsUsesCustomEventLogWithFilters(t *testing.T) {
	host := okHost(windowsFacts)
	result := call(t, windowsTool(host), `{"target":"local","kind":"logs","log":"Microsoft-Windows-PowerShell/Operational","name":"nginx","level":"error","since":"10m","lines":30}`)
	want := `Get-WinEvent -FilterHashtable @{LogName='Microsoft-Windows-PowerShell/Operational'; ProviderName='nginx'; Level=2; StartTime=(Get-Date).AddSeconds(-600)} -MaxEvents 30`
	if result.IsError || !host.Ran(want) {
		t.Fatalf("result = %+v, commands = %v, want %q", result, host.Commands(), want)
	}
	if err := shell.ReadOnly(shell.PowerShell, want); err != nil {
		t.Fatalf("shell.ReadOnly rejected %q: %v", want, err)
	}
}

func TestInspectWindowsLogsUsesWindowsPowerShellLogName(t *testing.T) {
	host := okHost(windowsFacts)
	result := call(t, windowsTool(host), `{"target":"local","kind":"logs","log":"Windows PowerShell"}`)
	want := "Get-WinEvent -LogName 'Windows PowerShell' -MaxEvents 50"
	if result.IsError || !host.Ran(want) {
		t.Fatalf("result = %+v, commands = %v, want %q", result, host.Commands(), want)
	}
	if err := shell.ReadOnly(shell.PowerShell, want); err != nil {
		t.Fatalf("shell.ReadOnly rejected %q: %v", want, err)
	}
}

func TestInspectRejectsUnsafeWindowsEventLogName(t *testing.T) {
	host := &targets.Host{Facts: windowsFacts}
	tool := windowsTool(host)
	for _, log := range []string{"-Bad", "System; whoami", "System' ; dir", "System\nwhoami"} {
		params, err := json.Marshal(map[string]string{"target": "local", "kind": "logs", "log": log})
		must.OK(t, err)
		result := call(t, tool, string(params))
		if !result.IsError || !strings.Contains(result.Text, "Event Log") {
			t.Fatalf("log %q result = %+v, want an Event Log name error", log, result)
		}
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for unsafe log names: %v", host.Commands())
	}
}

func TestInspectDescriptionDocumentsSinceRejectionOnPlainLogFiles(t *testing.T) {
	tool := toolOver(okHost(targets.LinuxFacts))
	description := tool.Spec.Description.String()
	if !strings.Contains(description, "plain log files") || !strings.Contains(description, "since is rejected") {
		t.Fatalf("description = %q, want the plain log file since restriction", description)
	}
	params := string(tool.Spec.Parameters)
	if !strings.Contains(params, "rejected on plain log files without journalctl") {
		t.Fatalf("parameters = %s, want the since restriction", params)
	}
	if !strings.Contains(params, `"log"`) || !strings.Contains(params, "Windows Event Log name") {
		t.Fatalf("parameters = %s, want the Windows Event Log parameter", params)
	}
}

func TestInspectRejectsInvalidParameters(t *testing.T) {
	host := &targets.Host{}
	tool := toolOver(host)
	for _, tc := range []struct {
		params string
		want   string
	}{
		{`{"kind":"services"}`, "target"},
		{`{"target":"local","kind":"processes"}`, "kind"},
		{`{"target":"local","kind":"service"}`, "name"},
		{`{"target":"local","kind":"service","name":"nginx; reboot"}`, "valid"},
		{`{"target":"local","kind":"service","name":"-Hevil"}`, "valid"},
		{`{"target":"local","kind":"logs","name":"-Hevil"}`, "valid"},
		{`{"target":"local","kind":"services","state":"paused"}`, "state"},
		{`{"target":"local","kind":"logs","level":"debug"}`, "level"},
		{`{"target":"local","kind":"logs","since":"yesterday"}`, "since"},
		{`{"target":"local","kind":"logs","since":"-10m"}`, "since"},
		{`{"target":"local","kind":"logs","lines":-1}`, "lines"},
		{`{"target":"local","kind":"logs","lines":` + strconv.Itoa(toolkit.MaxLinesCeiling+1) + `}`, "lines"},
	} {
		result := call(t, tool, tc.params)
		if !result.IsError || !strings.Contains(result.Text, tc.want) {
			t.Fatalf("params %s result = %+v, want error mentioning %q", tc.params, result, tc.want)
		}
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for invalid parameters: %v", host.Commands())
	}
}

func TestInspectAcceptsMaxLinesCeiling(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","lines":`+strconv.Itoa(toolkit.MaxLinesCeiling)+`}`)
	want := "journalctl -n " + strconv.Itoa(toolkit.MaxLinesCeiling) + " --no-pager"
	if result.IsError || !host.Ran(want) {
		t.Fatalf("result = %+v, commands = %v, want %q", result, host.Commands(), want)
	}
}

func TestInspectRejectsWrongParameterTypes(t *testing.T) {
	result := call(t, toolOver(&targets.Host{}), `{"target":"local","kind":"services","lines":"many"}`)
	if !result.IsError {
		t.Fatalf("result = %+v, want a decode error", result)
	}
}

func TestInspectSurfacesReadOnlyCheckFailure(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	exec := targets.Executor(host, targets.NewVault(nil))
	runner := target.Runner{
		Exec: exec,
		Resolve: func(ctx context.Context, name string) (remote.Target, remote.Profile, string, error) {
			parsed, err := remote.ParseTarget(name)
			if err != nil {
				return remote.Target{}, remote.Profile{}, "", err
			}
			hostInfo, err := exec.Profile(ctx, parsed)
			if err != nil {
				return remote.Target{}, remote.Profile{}, "", err
			}
			return parsed, hostInfo, "", nil
		},
		Check: func(remote.Dialect, string) error {
			return errors.New("write refused")
		},
	}
	result := call(t, inspect.Tool(runner), `{"target":"local","kind":"services"}`)
	if !result.IsError || !strings.Contains(result.Text, "write refused") {
		t.Fatalf("result = %+v, want the check error", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran after a refused check: %v", host.Commands())
	}
}

func TestInspectReportsResolveFailure(t *testing.T) {
	runner := target.Runner{
		Resolve: func(context.Context, string) (remote.Target, remote.Profile, string, error) {
			return remote.Target{}, remote.Profile{}, "", errors.New("cannot reach host")
		},
	}
	result := call(t, inspect.Tool(runner), `{"target":"missing","kind":"services"}`)
	if !result.IsError || !strings.Contains(result.Text, "cannot reach") {
		t.Fatalf("result = %+v, want the resolve error", result)
	}
}

func TestInspectReportsCommandFailure(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Code: 1, Stderr: "Failed to get properties"}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"service","name":"missing"}`)
	if !result.IsError || !strings.Contains(result.Text, "Failed to get properties") {
		t.Fatalf("result = %+v, want the command failure", result)
	}
}

func TestInspectReportsExitCodeWithoutStderr(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Code: 3}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"services"}`)
	if !result.IsError || !strings.Contains(result.Text, "exit 3") {
		t.Fatalf("result = %+v, want the exit code", result)
	}
}

func TestInspectReportsTimeout(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Killed: true}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"logs"}`)
	if !result.IsError || !strings.Contains(result.Text, "timed out") {
		t.Fatalf("result = %+v, want a timeout", result)
	}
}

func TestInspectReturnsContextErrorWhenCancelled(t *testing.T) {
	host := okHost(targets.LinuxFacts)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := toolOver(host).Run(ctx, json.RawMessage(`{"target":"local","kind":"services"}`), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if result.IsError {
		t.Fatalf("result = %+v, want no tool error result", result)
	}
}

func TestInspectSurfacesStatusOutputOnNonZeroExit(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Code: 3, Stdout: "● nginx.service - inactive\nlast log line"}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"service","name":"nginx"}`)
	if result.IsError || !strings.Contains(result.Text, "exit 3") || !strings.Contains(result.Text, "● nginx.service - inactive\nlast log line") {
		t.Fatalf("result = %+v, want exit status and unit status output", result)
	}
}

func TestInspectSurfacesStderrAlongsideStatusOutputOnNonZeroExit(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Code: 1, Stdout: "no matches", Stderr: "grep: warning"}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","name":"nginx"}`)
	if result.IsError || !strings.Contains(result.Text, "exit 1") || !strings.Contains(result.Text, "no matches") || !strings.Contains(result.Text, "stderr:\ngrep: warning") {
		t.Fatalf("result = %+v, want exit status, stdout and stderr", result)
	}
}

func TestInspectHonorsLinesAboveDefaultMaxLines(t *testing.T) {
	var output strings.Builder
	for i := 1; i <= 200; i++ {
		output.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Code: 3, Stdout: output.String()}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","lines":200}`)
	if result.IsError || !strings.Contains(result.Text, "exit 3\n") || !strings.Contains(result.Text, "line 1\n") || !strings.Contains(result.Text, "line 200") || strings.Contains(result.Text, "omitted") {
		t.Fatalf("result = %+v, want exit status and all 200 lines without compaction", result)
	}
}

func numberedLines(count int) string {
	var output strings.Builder
	for i := 1; i <= count; i++ {
		output.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	return output.String()
}

func TestInspectHonorsLinesAboveDefaultMaxLinesOnZeroExit(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Stdout: numberedLines(200)}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","lines":200}`)
	if result.IsError || !strings.Contains(result.Text, "line 1\n") || !strings.Contains(result.Text, "line 200") || strings.Contains(result.Text, "omitted") || strings.Contains(result.Text, "exit") {
		t.Fatalf("result = %+v, want all 200 lines without exit status or compaction", result)
	}
}

func TestInspectCompactsOutputToDefaultMaxLinesWhenLinesIsLower(t *testing.T) {
	output := numberedLines(200)
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Stdout: output}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","lines":50}`)
	want := toolkit.Compact(output, toolkit.DefaultMaxLines)
	if result.IsError || !strings.HasSuffix(result.Text, want) || !strings.Contains(result.Text, "… 80 lines omitted …") {
		t.Fatalf("result = %+v, want output compacted to %d lines with the omitted marker", result, toolkit.DefaultMaxLines)
	}
}

func TestInspectCompactsStderrToQuarterOfTheLimit(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Stdout: "ok", Stderr: numberedLines(100)}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","lines":200}`)
	want := "… 50 lines omitted …"
	if result.IsError || !strings.Contains(result.Text, want) {
		t.Fatalf("result = %+v, want stderr compacted with %q", result, want)
	}
}

func TestInspectSurfacesStderrOnZeroExit(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{Stdout: "ok output", Stderr: "warning: deprecated config"}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"logs","lines":10}`)
	if result.IsError || !strings.Contains(result.Text, "ok output") || !strings.Contains(result.Text, "stderr:\nwarning: deprecated config") || strings.Contains(result.Text, "exit") {
		t.Fatalf("result = %+v, want stdout and stderr without an exit status", result)
	}
}

func TestInspectReportsNoOutput(t *testing.T) {
	host := &targets.Host{Facts: targets.LinuxFacts, Respond: func(string) command.Result {
		return command.Result{}
	}}
	result := call(t, toolOver(host), `{"target":"local","kind":"services"}`)
	if result.IsError || !strings.HasSuffix(result.Text, "no output") {
		t.Fatalf("result = %+v, want no output", result)
	}
}
