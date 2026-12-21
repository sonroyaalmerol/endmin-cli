package opstools_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

func kitOver(host *targets.Host) (opstools.Kit, map[string]toolkit.Tool) {
	kit := opstools.New(opstools.Deps{Exec: targets.Executor(host, targets.NewVault(nil))})
	tools := map[string]toolkit.Tool{}
	for _, tool := range kit.Tools() {
		tools[tool.Spec.Name] = tool
	}
	return kit, tools
}

func call(t *testing.T, tool toolkit.Tool, params string) adapter.ToolResult {
	t.Helper()
	result, err := tool.Run(t.Context(), json.RawMessage(params), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestExecIntroducesATargetOnceAndRefusesChanges(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "up 3 days"} }}
	_, tools := kitOver(host)
	first := call(t, tools[opstools.ExecName], `{"command":"uptime"}`)
	if !strings.Contains(first.Text, "Target local: Ubuntu 24.04 LTS") || !strings.Contains(first.Text, "Commands run in POSIX sh") || !strings.Contains(first.Text, "exit 0") || !strings.Contains(first.Text, "up 3 days") {
		t.Fatalf("first result:\n%s", first.Text)
	}
	second := call(t, tools[opstools.ExecName], `{"command":"uptime"}`)
	if strings.Contains(second.Text, "Target local") {
		t.Fatalf("the target was introduced twice:\n%s", second.Text)
	}
	refused := call(t, tools[opstools.ExecName], `{"command":"systemctl restart nginx"}`)
	if !refused.IsError || !strings.Contains(refused.Text, "Not run") || host.Ran("restart") {
		t.Fatalf("a change was not refused: %+v", refused)
	}
}

func TestExecPointsAtTheManualWhenAFlagIsRejected(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result {
		return adapter.Result{Code: 1, Stderr: "ss: invalid option -- 'Q'"}
	}}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.ExecName], `{"command":"ss -Q"}`)
	if !result.IsError || !strings.Contains(result.Text, "read it with ops_manual") {
		t.Fatalf("result:\n%s", result.Text)
	}
}

func TestManualIsReadOnTheTargetAndRemembered(t *testing.T) {
	page := "SS(8)\nNAME\n ss - socket statistics\nOPTIONS\n -t, --tcp\n  Display TCP sockets.\n -l, --listening\n  Display only listening sockets.\n -p, --processes\n  Show process using socket."
	host := &targets.Host{Respond: func(script string) adapter.Result {
		if strings.Contains(script, "man 'ss'") {
			return adapter.Result{Stdout: page}
		}
		return adapter.Result{Code: 3}
	}}
	kit, tools := kitOver(host)
	if kit.Consulted(remote.Target{}, remote.Sh, "ss") {
		t.Fatal("consulted before reading")
	}
	result := call(t, tools[opstools.ManualName], `{"command":"ss","topic":"--listening"}`)
	if result.IsError || !strings.Contains(result.Text, "1 lines mention") || !strings.Contains(result.Text, "Display only listening") || strings.Contains(result.Text, "Show process") {
		t.Fatalf("topic excerpt:\n%s", result.Text)
	}
	if !kit.Consulted(remote.Target{}, remote.Sh, "ss") {
		t.Fatal("reading the manual was not remembered")
	}
	missing := call(t, tools[opstools.ManualName], `{"command":"zzz"}`)
	if !missing.IsError || !strings.Contains(missing.Text, "not installed") || kit.Consulted(remote.Target{}, remote.Sh, "zzz") {
		t.Fatalf("missing program: %+v", missing)
	}
	none := call(t, tools[opstools.ManualName], `{"command":"ss","topic":"--bogus"}`)
	if !strings.Contains(none.Text, "likely has no such flag") {
		t.Fatalf("absent topic:\n%s", none.Text)
	}
	if bad := call(t, tools[opstools.ManualName], `{"command":"ss;reboot now"}`); !bad.IsError || len(host.Commands()) != 3 {
		t.Fatalf("an unsafe command name was accepted: %+v after %d commands", bad, len(host.Commands()))
	}
}

func TestKubectlReadBuildsTheCommandAndTrimsJSON(t *testing.T) {
	pod := `{"kind":"Pod","metadata":{"name":"api-0","managedFields":[{"manager":"kubectl"}],"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{...}","team":"web"}},"status":{"phase":"Running"}}`
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: pod} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"get","resource":"pod","name":"api-0","namespace":"web","context":"prod","output":"json"}`)
	if !host.Ran(`'kubectl' '--context' 'prod' 'get' 'pod' 'api-0' '--namespace' 'web' '--output' 'json'`) {
		t.Fatalf("ran %v", host.Commands())
	}
	if strings.Contains(result.Text, "managedFields") || strings.Contains(result.Text, "last-applied") || !strings.Contains(result.Text, `"team": "web"`) {
		t.Fatalf("result:\n%s", result.Text)
	}
	secret := call(t, tools[opstools.KubectlName], `{"verb":"get","resource":"secret","name":"db","output":"json"}`)
	if !secret.IsError || host.Ran("'secret'") {
		t.Fatalf("secret data was read: %+v", secret)
	}
	logs := call(t, tools[opstools.KubectlName], `{"verb":"logs","resource":"deploy","name":"api","since":"10m"}`)
	if logs.IsError || !host.Ran(`'kubectl' 'logs' 'deploy/api' '--tail' '200' '--since' '10m'`) {
		t.Fatalf("logs: %+v", logs)
	}
}

func TestHTTPCheckReportsOneLine(t *testing.T) {
	host := &targets.Host{Respond: func(script string) adapter.Result {
		return adapter.Result{Stdout: "\n@@endmin-http 503 0.120 10.0.0.5 0 \n"}
	}}
	kit := opstools.New(opstools.Deps{Exec: targets.Executor(host, targets.NewVault(map[string]string{"tok": "t0ken-value"}))})
	var check toolkit.Tool
	for _, tool := range kit.Tools() {
		if tool.Spec.Name == opstools.HTTPCheckName {
			check = tool
		}
	}
	result := call(t, check, `{"url":"https://api.example.com/health","expect_status":200,"headers":{"Authorization":"Bearer {{secret:tok}}"}}`)
	if !result.IsError || !strings.Contains(result.Text, "HTTP 503 in 0.120s from 10.0.0.5, certificate verified; EXPECTED 200") {
		t.Fatalf("result:\n%s", result.Text)
	}
	if !host.Ran(`'--header' 'Authorization: Bearer '"${ENDMIN_SECRET_0}"`) || !host.Ran("ENDMIN_SECRET_0='t0ken-value'") {
		t.Fatalf("the header did not bind the secret: %v", host.Commands())
	}
	if !call(t, check, `{"url":"file:///etc/passwd"}`).IsError {
		t.Fatal("a file URL was accepted")
	}
}

func TestTargetsListsConcreteSSHHosts(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(config, []byte("Host web-1 web-2\n  User deploy\nHost *.internal !bastion\nHost db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := &targets.Host{}
	kit := opstools.New(opstools.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), SSHConfig: config})
	var targets toolkit.Tool
	for _, tool := range kit.Tools() {
		if tool.Spec.Name == opstools.TargetsName {
			targets = tool
		}
	}
	result := call(t, targets, `{"probe":["local"]}`)
	if !strings.Contains(result.Text, "ssh hosts: web-1 web-2 db") || !strings.Contains(result.Text, "local: Ubuntu") {
		t.Fatalf("result:\n%s", result.Text)
	}
	if names := toolkit.Names(kit.Tools()); !slices.Contains(names, opstools.ManualName) {
		t.Fatalf("tools = %v", names)
	}
}

// Gemini refuses a whole request for one schema with an empty choice.
func TestNoOpsToolOffersAnEmptyChoice(t *testing.T) {
	_, tools := kitOver(&targets.Host{})
	for name, tool := range tools {
		if testkit.EmptyChoice(t, tool.Spec.Parameters) {
			t.Errorf("%s has an empty value in an enum", name)
		}
	}
}
