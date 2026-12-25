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
	for _, tool := range kit.Tools(nil) {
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

func TestKubectlRolloutNeedsResourceAndNameSeparately(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "ok"} }}
	_, tools := kitOver(host)
	missingName := call(t, tools[opstools.KubectlName], `{"verb":"rollout-status","resource":"deploy"}`)
	if !missingName.IsError || !strings.Contains(missingName.Text, "needs name") || len(host.Commands()) != 0 {
		t.Fatalf("missing name = %+v after %v", missingName, host.Commands())
	}
	missingResource := call(t, tools[opstools.KubectlName], `{"verb":"rollout-history","name":"api"}`)
	if !missingResource.IsError || !strings.Contains(missingResource.Text, "needs resource") || len(host.Commands()) != 0 {
		t.Fatalf("missing resource = %+v after %v", missingResource, host.Commands())
	}
}

func TestKubectlLogsAcceptsASelectorWithoutAName(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "line"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"logs","resource":"pod","selector":"app=api","namespace":"web"}`)
	if result.IsError || !host.Ran(`'kubectl' 'logs' '--tail' '200' '--namespace' 'web' '--selector' 'app=api'`) {
		t.Fatalf("a selector was not passed: %+v after %v", result, host.Commands())
	}
}

func TestKubectlLogsUsesAResourcePodNameAsTheSubject(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "line"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"logs","resource":"nimbus-mariadb-0"}`)
	if result.IsError || !host.Ran(`'kubectl' 'logs' 'nimbus-mariadb-0' '--tail' '200'`) {
		t.Fatalf("a pod name in resource was not the subject: %+v after %v", result, host.Commands())
	}
}

func TestKubectlLogsNeedsNameOrSelectorForAKindAlone(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "line"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"logs","resource":"deploy"}`)
	if !result.IsError || !strings.Contains(result.Text, "name") || !strings.Contains(result.Text, "selector") || len(host.Commands()) != 0 {
		t.Fatalf("a kind alone = %+v after %v, want an error naming name and selector", result, host.Commands())
	}
}

func TestKubectlLogsUsesTheNameWhenBothNameAndSelectorAreSet(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "line"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"logs","resource":"pod","name":"api-0","selector":"app=api"}`)
	if result.IsError || !host.Ran(`'kubectl' 'logs' 'api-0' '--tail' '200'`) || host.Ran(`'--selector' 'app=api'`) {
		t.Fatalf("logs with name and selector did not use only the name: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopPassesASelector(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "api-0 1m 10Mi"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"pods","selector":"app=api"}`)
	if result.IsError || !host.Ran(`'kubectl' 'top' 'pods' '--selector' 'app=api'`) {
		t.Fatalf("top did not pass the selector: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopUsesTheNameWhenBothNameAndSelectorAreSet(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "api-0 1m 10Mi"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"pods","name":"api-0","selector":"app=api"}`)
	if result.IsError || !host.Ran(`'kubectl' 'top' 'pods' 'api-0'`) || host.Ran(`'--selector' 'app=api'`) {
		t.Fatalf("top with name and selector did not use only the name: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopUsesAResourcePodNameAsAPodSubject(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "api-0 1m 10Mi"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"api-0"}`)
	if result.IsError || !host.Ran(`'kubectl' 'top' 'pod' 'api-0'`) {
		t.Fatalf("a pod name in resource was not a pod subject: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopUsesAKindSlashNameAsAPodSubject(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "api-0 1m 10Mi"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"pod/api-0"}`)
	if result.IsError || !host.Ran(`'kubectl' 'top' 'pod' 'api-0'`) {
		t.Fatalf("a pod kind/name was not a pod subject: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopKeepsAKindWithoutASubject(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "node-1 100m 10%"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"nodes"}`)
	if result.IsError || !host.Ran(`'kubectl' 'top' 'nodes'`) {
		t.Fatalf("bare top nodes was not kept: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopKeepsAKindWithANodeName(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "node-1 100m 10%"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"nodes","name":"node-1"}`)
	if result.IsError || !host.Ran(`'kubectl' 'top' 'nodes' 'node-1'`) {
		t.Fatalf("top nodes did not keep its node name: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopUsesANodeKindSlashNameAsANodeSubject(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "node-1 100m 10%"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"node/node-1"}`)
	if result.IsError || !host.Ran(`'kubectl' 'top' 'node' 'node-1'`) {
		t.Fatalf("a node kind/name was not a node subject: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopKeepsABarePodKind(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "api-0 1m 10Mi"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"pods"}`)
	if result.IsError || !host.Ran(`'kubectl' 'top' 'pods'`) {
		t.Fatalf("bare top pods was not kept: %+v after %v", result, host.Commands())
	}
}

func TestKubectlTopRefusesAKindSlashNameThatIsNotAPodOrNode(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "ok"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"deploy/api"}`)
	if !result.IsError || !strings.Contains(result.Text, "pods and nodes") || len(host.Commands()) != 0 {
		t.Fatalf("top deploy/api = %+v after %v, want a refusal naming pods and nodes", result, host.Commands())
	}
}

func TestKubectlTopRefusesAKindAloneThatIsNotAPodOrNode(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "ok"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"top","resource":"deploy"}`)
	if !result.IsError || !strings.Contains(result.Text, "pods and nodes") || !strings.Contains(result.Text, "name") || !strings.Contains(result.Text, "selector") || len(host.Commands()) != 0 {
		t.Fatalf("top deploy = %+v after %v, want a refusal naming pods and nodes and name and selector", result, host.Commands())
	}
}

func TestKubectlLogsUsesAKindSlashNameAsTheSubject(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "line"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"logs","resource":"deploy/api"}`)
	if result.IsError || !host.Ran(`'kubectl' 'logs' 'deploy/api' '--tail' '200'`) {
		t.Fatalf("a kind/name in resource was not the subject: %+v after %v", result, host.Commands())
	}
}

func TestKubectlLogsNeedsNameOrSelectorForAReplicationControllerKind(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "line"} }}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.KubectlName], `{"verb":"logs","resource":"rc"}`)
	if !result.IsError || !strings.Contains(result.Text, "name") || !strings.Contains(result.Text, "selector") || len(host.Commands()) != 0 {
		t.Fatalf("the rc kind alone = %+v after %v, want an error naming name and selector", result, host.Commands())
	}
}

func TestHTTPCheckKeepsAStatusLineAfterABodyWithTheMarker(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result {
		return adapter.Result{Stdout: "before @@endmin-http in body after\n@@endmin-http 200 0.100 10.0.0.5 0 \n"}
	}}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.HTTPCheckName], `{"url":"https://api.example.com/health","expect_status":200,"body_lines":10}`)
	if result.IsError || !strings.Contains(result.Text, "HTTP 200 in 0.100s from 10.0.0.5") || !strings.Contains(result.Text, "before @@endmin-http in body after") {
		t.Fatalf("result:\n%s", result.Text)
	}
}

func TestNetCheckRejectsAClosedPortThatMentionsOpenElsewhere(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result {
		return adapter.Result{Stdout: "dns: 192.0.2.1\ntcp 192.0.2.1:443 closed or filtered\ntls: certificate is open"}
	}}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.NetCheckName], `{"host":"192.0.2.1","port":443}`)
	if !result.IsError {
		t.Fatalf("a closed port was reported open:\n%s", result.Text)
	}
}

func TestNetCheckAcceptsTheExactOpenTCPLine(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result {
		return adapter.Result{Stdout: "dns: 192.0.2.1\ntcp 192.0.2.1:443 open\ntls: certificate verified"}
	}}
	_, tools := kitOver(host)
	result := call(t, tools[opstools.NetCheckName], `{"host":"192.0.2.1","port":443}`)
	if result.IsError {
		t.Fatalf("an open port was reported closed:\n%s", result.Text)
	}
}

func TestNetScriptUsesPOSIXFallbacksAndBracketsIPv6(t *testing.T) {
	host := &targets.Host{Respond: func(string) adapter.Result { return adapter.Result{Stdout: "dns: no answer\ntcp host:443 open"} }}
	_, tools := kitOver(host)
	call(t, tools[opstools.NetCheckName], `{"host":"2001:db8::1","port":443,"tls":true}`)
	call(t, tools[opstools.NetCheckName], `{"host":"api.example.com","port":443,"tls":true}`)
	call(t, tools[opstools.NetCheckName], `{"host":"10.0.0.5","port":443,"tls":true}`)
	for _, fallback := range []string{"limited()", "lookup()", "command -v getent", "command -v host", "command -v nslookup", "command -v timeout"} {
		if !host.Ran(fallback) {
			t.Fatalf("scripts lack %q: %v", fallback, host.Commands())
		}
	}
	if !host.Ran("-connect '[2001:db8::1]:443' 2>/dev/null") || host.Ran("-servername '2001:db8::1'") {
		t.Fatalf("IPv6 TLS connect was not bracketed or was given a server name: %v", host.Commands())
	}
	if !host.Ran("-connect 'api.example.com:443' -servername 'api.example.com'") {
		t.Fatalf("hostname TLS connect lacked its server name: %v", host.Commands())
	}
	if !host.Ran("-connect '10.0.0.5:443' 2>/dev/null") || host.Ran("-servername '10.0.0.5'") {
		t.Fatalf("IP literal TLS connect was given a server name: %v", host.Commands())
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
