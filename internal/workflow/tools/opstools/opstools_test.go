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
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/diff"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/inspect"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/query"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

func kitOver(host *targets.Host) (opstools.Kit, map[string]toolkit.Tool) {
	kit := opstools.New(opstools.Deps{Exec: targets.Executor(host, targets.NewVault(nil))})
	tools := map[string]toolkit.Tool{}
	for _, tool := range kit.Tools(nil) {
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

func TestTargetsListsConcreteSSHHosts(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(config, []byte("Host web-1 web-2\n  User deploy\nHost *.internal !bastion\nHost db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := &targets.Host{}
	kit := opstools.New(opstools.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), SSHConfig: config})
	var targets toolkit.Tool
	for _, tool := range kit.Tools(nil) {
		if tool.Spec.Name == opstools.TargetsName {
			targets = tool
		}
	}
	result := call(t, targets, `{"probe":["local"]}`)
	if !strings.Contains(result.Text, "ssh hosts: web-1 web-2 db") || !strings.Contains(result.Text, "local: Ubuntu") {
		t.Fatalf("result:\n%s", result.Text)
	}
	if names := toolkit.Names(kit.Tools(nil)); !slices.Contains(names, opstools.ManualName) {
		t.Fatalf("tools = %v", names)
	}
}

func TestKitRegistersStructuredOpsTools(t *testing.T) {
	_, tools := kitOver(&targets.Host{})
	for _, name := range []string{query.Name, diff.Name, inspect.Name} {
		if _, ok := tools[name]; !ok {
			t.Errorf("tool %s is not registered", name)
		}
	}
}

func TestNewOpsToolsShareTheTargetIntroduction(t *testing.T) {
	host := &targets.Host{Respond: func(script string) adapter.Result {
		switch {
		case strings.Contains(script, "/etc/app-left"):
			return adapter.Result{Stdout: "left\n"}
		case strings.Contains(script, "/etc/app-right"):
			return adapter.Result{Stdout: "right\n"}
		default:
			return adapter.Result{Stdout: `{"state":"Running"}`}
		}
	}}
	_, tools := kitOver(host)
	first := call(t, tools[query.Name], `{"target":"local","path":"/etc/app.json","query":".state"}`)
	if !strings.Contains(first.Text, "Target local: Ubuntu 24.04 LTS") || !strings.Contains(first.Text, `"Running"`) {
		t.Fatalf("first result did not introduce the target or query the file:\n%s", first.Text)
	}
	second := call(t, tools[inspect.Name], `{"target":"local","kind":"service","name":"nginx"}`)
	if second.IsError || !strings.Contains(second.Text, `{"state":"Running"}`) {
		t.Fatalf("the inspect tool did not run:\n%s", second.Text)
	}
	if strings.Contains(second.Text, "Target local") {
		t.Fatalf("the inspect tool introduced the target again:\n%s", second.Text)
	}
	diffed := call(t, tools[diff.Name], `{"left":{"target":"local","command":"cat /etc/app-left"},"right":{"target":"local","command":"cat /etc/app-right"}}`)
	if diffed.IsError || !strings.Contains(diffed.Text, "-left") || !strings.Contains(diffed.Text, "+right") {
		t.Fatalf("the diff tool did not compare the outputs:\n%s", diffed.Text)
	}
	if strings.Contains(diffed.Text, "Target local") {
		t.Fatalf("the diff tool introduced the target again:\n%s", diffed.Text)
	}
}

func TestDiffIntroducesTheTargetWhenItIsTheFirstCall(t *testing.T) {
	host := &targets.Host{Respond: func(script string) adapter.Result {
		if strings.Contains(script, "/etc/app-left") {
			return adapter.Result{Stdout: "left\n"}
		}
		return adapter.Result{Stdout: "right\n"}
	}}
	_, tools := kitOver(host)
	result := call(t, tools[diff.Name], `{"left":{"target":"local","command":"cat /etc/app-left"},"right":{"target":"local","command":"cat /etc/app-right"}}`)
	if result.IsError || !strings.HasPrefix(result.Text, "Target local: Ubuntu 24.04 LTS") || strings.Count(result.Text, "Target local") != 1 || !strings.Contains(result.Text, "-left") || !strings.Contains(result.Text, "+right") {
		t.Fatalf("first result did not introduce the target once before the diff:\n%s", result.Text)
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

func TestManualScriptChecksForColBeforePiping(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "NAME\n ss"} }}
	_, tools := kitOver(host)
	call(t, tools[opstools.ManualName], `{"command":"ss"}`)
	call(t, tools[opstools.ManualName], `{"command":"git status"}`)
	if !host.Ran("strip() { if command -v col >/dev/null 2>&1; then col -bx; else cat; fi; }") ||
		!host.Ran("man 'ss' 2>/dev/null | strip") || !host.Ran("git help 'status' 2>/dev/null | strip") {
		t.Fatalf("manual scripts did not guard col: %v", host.Commands())
	}
}

func TestExecReadsClusterAndNetworkState(t *testing.T) {
	for _, tc := range []struct {
		command string
		read    bool
	}{
		{"kubectl get pods -n web", true},
		{"kubectl describe deployment api", true},
		{"kubectl logs deploy/api --tail=200", true},
		{"kubectl get secret db -o json", false},
		{"kubectl delete pod api", false},
		{"curl -s -o /dev/null -w '%{time_total}' https://example.com", true},
		{"curl -vI https://example.com", true},
		{"curl --head https://example.com", true},
		{"curl -d data https://example.com", false},
		{"curl -o file https://example.com", false},
		{"ss -tulpn", true},
		{"ss -lnt", true},
		{"ss -K dst :443", false},
		{"dig example.com A +short", true},
		{"nc -z example.com 443", true},
		{"nc -zv example.com 443", true},
		{"nc -zvl 443", false},
		{"nc -zve id example.com 443", false},
		{"nc example.com 443", false},
	} {
		host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{} }}
		_, tools := kitOver(host)
		params, err := json.Marshal(map[string]string{"command": tc.command})
		if err != nil {
			t.Fatal(err)
		}
		got := call(t, tools[opstools.ExecName], string(params))
		if got.IsError == tc.read || host.Ran(tc.command) != tc.read {
			t.Errorf("%s: ran %t, want %t, result %+v", tc.command, host.Ran(tc.command), tc.read, got)
		}
	}
}
