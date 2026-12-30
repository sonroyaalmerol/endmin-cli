package query_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/query"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/target"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

func toolOver(host *targets.Host) toolkit.Tool {
	exec := targets.Executor(host, targets.NewVault(nil))
	runner := target.Runner{
		Exec: exec,
		Resolve: func(ctx context.Context, name string) (remote.Target, remote.Profile, string, error) {
			parsed, err := remote.ParseTarget(name)
			if err != nil {
				return remote.Target{}, remote.Profile{}, "", err
			}
			profile, err := exec.Profile(ctx, parsed)
			if err != nil {
				return remote.Target{}, remote.Profile{}, "", err
			}
			return parsed, profile, "Target " + profile.Summary() + "\n\n", nil
		},
		Check: func(dialect remote.Dialect, command string) error {
			return shell.ReadOnly(shell.Dialect(dialect), command)
		},
	}
	return query.Tool(runner)
}

func inputTool() toolkit.Tool {
	return query.Tool(target.Runner{})
}

func call(t *testing.T, tool toolkit.Tool, params string) adapter.ToolResult {
	t.Helper()
	result, err := tool.Run(t.Context(), json.RawMessage(params), nil)
	must.OK(t, err)
	return result
}

func TestQueryJSONInputRunsExpression(t *testing.T) {
	result := call(t, inputTool(), `{"query":".items[].name","input":"{\"items\":[{\"name\":\"api\"},{\"name\":\"web\"}]}"}`)
	if result.IsError || result.Text != "\"api\"\n\"web\"" {
		t.Fatalf("result = %+v, want quoted api and web lines", result)
	}
}

func TestQueryMultiDocumentYAMLInput(t *testing.T) {
	result := call(t, inputTool(), `{"query":".name","input":"name: api\n---\nname: web\n"}`)
	if result.IsError || result.Text != "\"api\"\n\"web\"" {
		t.Fatalf("result = %+v, want both documents", result)
	}
}

func TestQueryRawPrintsStringsWithoutQuotes(t *testing.T) {
	result := call(t, inputTool(), `{"query":".name, .count","input":"{\"name\":\"web\",\"count\":2}","raw":true}`)
	if result.IsError || result.Text != "web\n2" {
		t.Fatalf("result = %+v, want unquoted web and 2", result)
	}
}

func TestQuerySlurpCombinesDocuments(t *testing.T) {
	result := call(t, inputTool(), `{"query":"map(.a)","input":"a: 1\n---\na: 2\n","slurp":true}`)
	if result.IsError || result.Text != "[1,2]" {
		t.Fatalf("result = %+v, want [1,2]", result)
	}
}

func TestQueryAutoFormatFallsBackToYAMLFlowMapping(t *testing.T) {
	result := call(t, inputTool(), `{"query":".a","input":"{a: 1}","raw":true}`)
	if result.IsError || result.Text != "1" {
		t.Fatalf("result = %+v, want 1 from a YAML flow mapping", result)
	}
}

func TestQueryNormalizesYAMLValues(t *testing.T) {
	result := call(t, inputTool(), `{"query":"[.count, .flag, .items[1]]","input":"count: 3\nflag: true\nitems:\n  - 10\n  - 20\n"}`)
	if result.IsError || result.Text != "[3,true,20]" {
		t.Fatalf("result = %+v, want [3,true,20]", result)
	}
}

func TestQueryNormalizesYAMLNonStringKey(t *testing.T) {
	result := call(t, inputTool(), `{"query":".[\"1\"]","input":"1: one\n","raw":true}`)
	if result.IsError || result.Text != "one" {
		t.Fatalf("result = %+v, want one", result)
	}
}

func TestQueryReadsYAMLFileOnTarget(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: "metadata:\n  name: web\n"}
	}}
	result := call(t, toolOver(host), `{"query":".metadata.name","target":"local","path":"/etc/k8s/ns.yaml","raw":true}`)
	if result.IsError || !strings.HasSuffix(result.Text, "web") {
		t.Fatalf("result = %+v, want web", result)
	}
	if !host.Ran(`head -c 1048577 -- '/etc/k8s/ns.yaml'`) {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestQueryRunsReadOnlyCommandOnTarget(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: `{"status":{"phase":"Running"}}`}
	}}
	result := call(t, toolOver(host), `{"query":".status.phase","target":"local","command":"cat /etc/app.json","raw":true}`)
	if result.IsError || !strings.HasSuffix(result.Text, "Running") {
		t.Fatalf("result = %+v, want Running", result)
	}
	if !host.Ran("cat /etc/app.json") {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestQueryRefusesCredentialPathOnTarget(t *testing.T) {
	host := &targets.Host{}
	result := call(t, toolOver(host), `{"query":".","target":"local","path":"/home/deploy/.ssh/id_rsa"}`)
	if !result.IsError || !strings.Contains(result.Text, "credential") {
		t.Fatalf("result = %+v, want a credential refusal", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for a credential path: %v", host.Commands())
	}
}

func TestQueryRefusesWriteCommandOnTarget(t *testing.T) {
	host := &targets.Host{}
	result := call(t, toolOver(host), `{"query":".","target":"local","command":"systemctl restart nginx"}`)
	if !result.IsError || !strings.Contains(result.Text, "Not run") {
		t.Fatalf("result = %+v, want the write refused", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for a write: %v", host.Commands())
	}
}

func TestQueryReportsFilePathFailure(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Code: 1, Stderr: "head: cannot open '/missing'"}
	}}
	result := call(t, toolOver(host), `{"query":".","target":"local","path":"/missing"}`)
	if !result.IsError || !strings.Contains(result.Text, "cannot open") {
		t.Fatalf("result = %+v, want the read error", result)
	}
}

func TestQueryReportsCommandFailure(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Code: 1, Stderr: "cat: /etc/app.json: No such file or directory"}
	}}
	result := call(t, toolOver(host), `{"query":".","target":"local","command":"cat /etc/app.json"}`)
	if !result.IsError || !strings.Contains(result.Text, "No such file") {
		t.Fatalf("result = %+v, want the command failure", result)
	}
}

func TestQueryReportsTruncatedFile(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: strings.Repeat("a", 1<<20+1)}
	}}
	result := call(t, toolOver(host), `{"query":".","target":"local","path":"/etc/app/big.json"}`)
	if !result.IsError || !strings.Contains(result.Text, "cut at 1048576 bytes") {
		t.Fatalf("result = %+v, want a truncation error", result)
	}
}

func TestQueryReportsCommandTimeout(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Killed: true}
	}}
	result := call(t, toolOver(host), `{"query":".","target":"local","command":"cat /etc/app.json"}`)
	if !result.IsError || !strings.Contains(result.Text, "timed out") {
		t.Fatalf("result = %+v, want a timeout", result)
	}
}

func TestQueryRejectsMissingSource(t *testing.T) {
	result := call(t, inputTool(), `{"query":"."}`)
	if !result.IsError || !strings.Contains(result.Text, "exactly one") {
		t.Fatalf("result = %+v, want a source requirement", result)
	}
}

func TestQueryRejectsMultipleSources(t *testing.T) {
	result := call(t, inputTool(), `{"query":".","input":"{}","target":"local","path":"/etc/x"}`)
	if !result.IsError || !strings.Contains(result.Text, "exactly one") {
		t.Fatalf("result = %+v, want a source requirement", result)
	}
}

func TestQueryPathWithoutTargetDefaultsToLocal(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: `{"name":"web"}`}
	}}
	result := call(t, toolOver(host), `{"query":".name","path":"/etc/app.json","raw":true}`)
	if result.IsError || !strings.HasSuffix(result.Text, "web") {
		t.Fatalf("result = %+v, want web from the local target", result)
	}
	if !host.Ran(`head -c 1048577 -- '/etc/app.json'`) {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestQueryCommandWithoutTargetDefaultsToLocal(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: `{"name":"web"}`}
	}}
	result := call(t, toolOver(host), `{"query":".name","command":"cat /etc/app.json","raw":true}`)
	if result.IsError || !strings.HasSuffix(result.Text, "web") {
		t.Fatalf("result = %+v, want web from the local target", result)
	}
	if !host.Ran("cat /etc/app.json") {
		t.Fatalf("commands = %v", host.Commands())
	}
}

func TestQueryRejectsInvalidExpression(t *testing.T) {
	result := call(t, inputTool(), `{"query":".foo[","input":"{}"}`)
	if !result.IsError || !strings.Contains(result.Text, "invalid query") {
		t.Fatalf("result = %+v, want a parse error", result)
	}
}

func TestQueryRejectsUnknownFormat(t *testing.T) {
	host := &targets.Host{}
	result := call(t, toolOver(host), `{"query":".","target":"local","path":"/etc/app.json","format":"toml"}`)
	if !result.IsError || !strings.Contains(result.Text, "format") {
		t.Fatalf("result = %+v, want a format error", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("a command ran before the format was checked: %v", host.Commands())
	}
}

func TestQueryRejectsEmptyDocument(t *testing.T) {
	result := call(t, inputTool(), `{"query":".","input":"# only a comment\n"}`)
	if !result.IsError || !strings.Contains(result.Text, "no JSON or YAML documents") {
		t.Fatalf("result = %+v, want a no-documents error", result)
	}
}

func TestQueryAutoFormatReportsInvalidJSON(t *testing.T) {
	result := call(t, inputTool(), `{"query":".","input":"{\"a\":"}`)
	if !result.IsError || !strings.Contains(result.Text, "invalid JSON") {
		t.Fatalf("result = %+v, want an invalid JSON error", result)
	}
}

func TestQueryPreservesLargeJSONIntegers(t *testing.T) {
	result := call(t, inputTool(), `{"query":"[.a, .b, .c]","input":"{\"a\":9007199254740993,\"b\":18446744073709551615,\"c\":999999999999999999999999999}"}`)
	if result.IsError || result.Text != "[9007199254740993,18446744073709551615,999999999999999999999999999]" {
		t.Fatalf("result = %+v, want exact integer digits", result)
	}
}

func TestQueryPreservesLargeYAMLInteger(t *testing.T) {
	result := call(t, inputTool(), `{"query":".id","input":"id: 18446744073709551615\n"}`)
	if result.IsError || result.Text != "18446744073709551615" {
		t.Fatalf("result = %+v, want exact integer digits", result)
	}
}

func TestQueryOutputsYAML(t *testing.T) {
	result := call(t, inputTool(), `{"query":".","input":"{\"name\":\"web\",\"count\":2}","output":"yaml"}`)
	if result.IsError || result.Text != "count: 2\nname: web" {
		t.Fatalf("result = %+v, want YAML mapping", result)
	}
}

func TestQueryOutputsMultiDocumentYAML(t *testing.T) {
	result := call(t, inputTool(), `{"query":".[].name","input":"[{\"name\":\"api\"},{\"name\":\"web\"}]","output":"yaml"}`)
	if result.IsError || result.Text != "api\n---\nweb" {
		t.Fatalf("result = %+v, want a YAML document separator", result)
	}
}

func TestQueryPreservesLargeIntegerInYAMLOutput(t *testing.T) {
	result := call(t, inputTool(), `{"query":".","input":"id: 18446744073709551615\n","output":"yaml"}`)
	if result.IsError || result.Text != "id: 18446744073709551615" {
		t.Fatalf("result = %+v, want an exact unquoted YAML integer", result)
	}
}

func TestQueryPrettyPrintsJSON(t *testing.T) {
	result := call(t, inputTool(), `{"query":".","input":"{\"a\":1}","pretty":true}`)
	if result.IsError || result.Text != "{\n  \"a\": 1\n}" {
		t.Fatalf("result = %+v, want two-space indented JSON", result)
	}
}

func TestQueryRawPrintsStringsWithoutQuotesInYAMLOutput(t *testing.T) {
	result := call(t, inputTool(), `{"query":".name","input":"{\"name\":\"true\"}","output":"yaml","raw":true}`)
	if result.IsError || result.Text != "true" {
		t.Fatalf("result = %+v, want the raw string", result)
	}
}

func TestQueryRejectsUnknownOutput(t *testing.T) {
	host := &targets.Host{}
	result := call(t, toolOver(host), `{"query":".","target":"local","path":"/etc/app.json","output":"toml"}`)
	if !result.IsError || !strings.Contains(result.Text, "output") {
		t.Fatalf("result = %+v, want an output error", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("a command ran before the output was checked: %v", host.Commands())
	}
}

func TestQueryReportsInvalidJSON(t *testing.T) {
	result := call(t, inputTool(), `{"query":".","format":"json","input":"{\"a\":}"}`)
	if !result.IsError || !strings.Contains(result.Text, "invalid JSON") {
		t.Fatalf("result = %+v, want an invalid JSON error", result)
	}
}

func TestQueryReportsInvalidYAML(t *testing.T) {
	result := call(t, inputTool(), `{"query":".","format":"yaml","input":"a: [1, 2\n"}`)
	if !result.IsError || !strings.Contains(result.Text, "invalid YAML") {
		t.Fatalf("result = %+v, want an invalid YAML error", result)
	}
}

func TestQueryReportsRuntimeError(t *testing.T) {
	result := call(t, inputTool(), `{"query":".a[]","input":"{\"a\":1}"}`)
	if !result.IsError || !strings.Contains(result.Text, "query") {
		t.Fatalf("result = %+v, want a runtime query error", result)
	}
}

func TestQueryReturnsContextErrorWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := inputTool().Run(ctx, json.RawMessage(`{"query":".","input":"{\"a\":1}"}`), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if result.IsError {
		t.Fatalf("result = %+v, want no tool error result", result)
	}
}

func TestQueryReturnsContextErrorWhenTargetResolveFailsAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runner := target.Runner{Resolve: func(context.Context, string) (remote.Target, remote.Profile, string, error) {
		return remote.Target{}, remote.Profile{}, "", errors.New("cannot reach host")
	}}
	result, err := query.Tool(runner).Run(ctx, json.RawMessage(`{"query":".","target":"missing","path":"/etc/app.json"}`), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if result.IsError {
		t.Fatalf("result = %+v, want no tool error result", result)
	}
}

func TestQueryReportsNoOutput(t *testing.T) {
	result := call(t, inputTool(), `{"query":"empty","input":"{\"a\":1}"}`)
	if result.IsError || result.Text != "no output" {
		t.Fatalf("result = %+v, want no output", result)
	}
}
