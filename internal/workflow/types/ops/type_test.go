package ops_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/gitops"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

func names(desc adapter.Description) []string {
	var out []string
	for _, tool := range desc.Tools {
		out = append(out, tool.Name)
	}
	return out
}

func TestTheOrchestratorDelegatesWhenAWorkerIsConfigured(t *testing.T) {
	withWorker := spec.ModelConfig{
		Roles: map[spec.Role][]string{spec.Technician: {"ollama-cloud/deepseek-v4.1-flash"}},
	}
	typ := ops.Type()
	primary := names(typ.Describe(withWorker))
	if want := []string{"ops_worker", "ops_targets", "ops_manual", "ops_exec", "ops_wait", "ops_change_history", "backup", "secret_request", "secret_generate", "workflow_finish", "mem_artifact_read", "mem_artifact_diff", "mem_artifact_commit", "mem_state_kv", "mem_recall"}; !slices.Equal(primary, want) {
		t.Fatalf("with a worker the orchestrator gets %v, want %v", primary, want)
	}
	partly := names(typ.Describe(spec.ModelConfig{Roles: map[spec.Role][]string{spec.WindowsTechnician: {"ollama-cloud/deepseek-v4.1-flash"}}}))
	if !slices.Contains(partly, "ops_worker") || !slices.Contains(partly, "ops_exec") {
		t.Fatalf("with a worker for one platform only, the orchestrator gets %v", partly)
	}
	alone := names(typ.Describe(spec.ModelConfig{}))
	want := append([]string{"ops_targets", "ops_manual", "ops_exec", "ops_query", "ops_diff", "ops_inspect", "version_check", "ops_wait"}, gitops.Names()...)
	if want = append(want, "cloudflare", "ops_change_history", "backup", "secret_request", "secret_generate", "workflow_finish", "mem_artifact_read", "mem_artifact_diff", "mem_artifact_commit", "mem_state_kv", "mem_recall"); !slices.Equal(alone, want) {
		t.Fatalf("without a worker the orchestrator gets %v, want %v", alone, want)
	}
	for _, name := range append(primary, alone...) {
		if !slices.Contains(typ.Tools, name) {
			t.Errorf("the host does not serve %s", name)
		}
	}
}

func TestOpsTaskRunsInParallel(t *testing.T) {
	task := ops.Task(adapter.Deps{})
	if task.Spec.Name != ops.TaskName {
		t.Fatalf("tool = %q, want %s", task.Spec.Name, ops.TaskName)
	}
	if task.Spec.ExecutionMode != adapter.ExecutionParallel {
		t.Fatalf("%s runs %q, want %q: it hands work to a worker", task.Spec.Name, task.Spec.ExecutionMode, adapter.ExecutionParallel)
	}
	if task.Spec.OnlyReads() {
		t.Fatalf("%s is marked read-only although it makes changes", task.Spec.Name)
	}
}

func TestOpsSessionsRefuseTheAgentsOwnShellAndEdits(t *testing.T) {
	driver, err := ops.New(adapter.Deps{Runner: &targets.Host{}, Vault: targets.NewVault(nil)})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bash", "run_shell_command", "write_file", "edit_file"} {
		if block, _ := driver.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: name}); block == nil || !block.Block {
			t.Errorf("%s is not blocked", name)
		}
	}
	if block, _ := driver.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: "ops_exec"}); block != nil {
		t.Error("ops_exec is blocked")
	}
}

func TestChangeHistoryReadsAnAuditLogOfStepPlansAfterARestart(t *testing.T) {
	agentDir := t.TempDir()
	logs := filepath.Join(agentDir, "ops-logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	entries := `{"time":"2026-12-22T10:00:00Z","plan":"restart endmin","phase":"approved"}` + "\n" +
		`{"time":"2026-12-22T10:00:01Z","plan":"restart endmin","step":1,"phase":"run","target":"local","command":"systemctl restart endmin","code":0}` + "\n"
	if err := os.WriteFile(filepath.Join(logs, "2026-12-22.jsonl"), []byte(entries), 0o600); err != nil {
		t.Fatal(err)
	}
	driver, err := ops.New(adapter.Deps{AgentDir: agentDir, Runner: &targets.Host{}, Vault: targets.NewVault(nil)})
	if err != nil {
		t.Fatal(err)
	}
	result, err := driver.Execute(t.Context(), "ops_change_history", "", nil, nil)
	if err != nil || result.IsError || !strings.Contains(result.Text, `"restart endmin"`) {
		t.Fatalf("history = %+v, %v", result, err)
	}
	if !strings.Contains(result.Text, "1. local: run ok, check not recorded") {
		t.Fatalf("history lost the recorded step: %+v", result.Text)
	}
}

func TestChangeHistorySaysSoWhenTheAuditLogIsEmpty(t *testing.T) {
	driver, err := ops.New(adapter.Deps{AgentDir: t.TempDir(), Runner: &targets.Host{}, Vault: targets.NewVault(nil)})
	if err != nil {
		t.Fatal(err)
	}
	result, err := driver.Execute(t.Context(), "ops_change_history", "", nil, nil)
	if err != nil || result.IsError || result.Text != "No changes have reported results in this Ops session." {
		t.Fatalf("history = %+v, %v", result, err)
	}
}

func TestTheOpsWorkersRequestsAreScreened(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		body += string(raw)
		if _, err := io.WriteString(w, testkit.LLMSubmit("## Findings\nx\n\n## Changes\nNone\n\n## Next\nNone\n", "done")); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OPS_TEST_KEY", "k")
	driver, err := ops.New(adapter.Deps{
		Runner: &targets.Host{},
		Vault:  targets.NewVault(nil),
		ToModel: modelio.NewGate(modelio.Func(func(_ context.Context, in modelio.Input) string {
			return strings.ReplaceAll(in.Text, "s3cret-value", "{{secret:x}}")
		})),
		Models: spec.ModelConfig{
			Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, APIKeyEnv: "OPS_TEST_KEY", Tools: spec.BoolPtr(true)}},
			Roles:     map[spec.Role][]string{spec.Technician: {"test/worker"}},
		}.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := driver.Execute(t.Context(), ops.WorkerName, "", json.RawMessage(`{"task":"log in with s3cret-value","targets":["local"]}`), nil)
	if err != nil || result.IsError {
		t.Fatalf("%+v, %v", result, err)
	}
	if strings.Contains(body, "s3cret-value") || !strings.Contains(body, "{{secret:x}}") {
		t.Fatalf("the worker was sent %s", body)
	}
}

const clusterFacts = "os=linux\nuser=me\nsudo=none\nappliance=no\ntools=kubectl \n"

// clusterHost answers kubectl for a cluster run by Argo CD.
func clusterHost() *targets.Host {
	return &targets.Host{Facts: clusterFacts, Respond: func(script string) command.Result {
		switch {
		case strings.Contains(script, "get-contexts"):
			return command.Result{Stdout: "prod\nstaging\n"}
		case strings.Contains(script, "current-context"):
			return command.Result{Stdout: "prod\n"}
		case strings.Contains(script, "'version'"):
			return command.Result{Stdout: `{"serverVersion":{"gitVersion":"v1.34.1+k3s1"}}`}
		case strings.Contains(script, "api-resources"):
			return command.Result{Stdout: "pods\napplications.argoproj.io\n", Code: 1}
		}
		return command.Result{}
	}}
}

func TestTheTechnicianFitsTheSystemsOfTheTask(t *testing.T) {
	roles := map[spec.Role][]string{}
	for _, role := range []spec.Role{spec.Technician, spec.LinuxTechnician, spec.WindowsTechnician, spec.NetworkTechnician, spec.KubernetesTechnician} {
		roles[role] = []string{"antigravity/" + role.String()}
	}
	network := &targets.Host{Facts: "os=freebsd\nrelease=OPNsense 26.1\nsudo=root\nappliance=yes\ntools=pfctl \n"}
	for name, tc := range map[string]struct {
		host   *targets.Host
		params string
		role   spec.Role
		notes  []string
		prompt string
	}{
		"a server":             {&targets.Host{}, `"targets":["web-2","web-1"]`, spec.LinuxTechnician, []string{"## Linux"}, "Target web-1: Ubuntu"},
		"a firewall":           {network, `"targets":["root@fw"]`, spec.NetworkTechnician, []string{"## Firewalls"}, "a network appliance"},
		"a cluster":            {clusterHost(), `"clusters":[{}]`, spec.KubernetesTechnician, []string{"## Kubernetes"}, "Cluster prod (kubectl context on local): Kubernetes v1.34.1+k3s1. Installed: Argo CD"},
		"a server and cluster": {clusterHost(), `"targets":["web-1"],"clusters":[{"context":"staging"}]`, spec.Technician, []string{"## Linux", "## Kubernetes"}, "Cluster staging"},
	} {
		t.Run(name, func(t *testing.T) {
			var model string
			var loop *toolloop.Loop
			driver, err := ops.New(adapter.Deps{Runner: tc.host, Vault: targets.NewVault(nil), Models: spec.ModelConfig{Roles: roles}.Now,
				AgentLoop: func(_ context.Context, key string, l *toolloop.Loop) (spec.StageOutput, error) {
					model, loop = key, l
					return spec.StageOutput{Outcome: spec.OutcomeDone, Markdown: "ok"}, nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			result, err := driver.Execute(t.Context(), ops.WorkerName, "", json.RawMessage(`{"task":"look",`+tc.params+`}`), nil)
			if err != nil || result.IsError {
				t.Fatalf("%+v, %v", result, err)
			}
			if model != "antigravity/"+tc.role.String() {
				t.Errorf("%s did it, want %s", model, tc.role)
			}
			system := "\n" + loop.SystemPrompt.String()
			if got := strings.Count(system, "\n## Linux") + strings.Count(system, "\n## Windows") + strings.Count(system, "\n## Firewalls") + strings.Count(system, "\n## Kubernetes"); got != len(tc.notes) {
				t.Errorf("told the notes of %d platforms, want %d", got, len(tc.notes))
			}
			for _, notes := range tc.notes {
				if !strings.Contains(system, notes) {
					t.Errorf("not told %q", notes)
				}
			}
			if !strings.Contains(loop.Prompt, tc.prompt) || !strings.HasSuffix(loop.Prompt, "look") {
				t.Errorf("the task reads:\n%s", loop.Prompt)
			}
		})
	}
}

func TestNoTechnicianStartsOnWhatCannotBeSurveyed(t *testing.T) {
	driver, err := ops.New(adapter.Deps{Runner: clusterHost(), Vault: targets.NewVault(nil),
		Models: spec.ModelConfig{Roles: map[spec.Role][]string{spec.WindowsTechnician: {"antigravity/x"}}}.Now,
		AgentLoop: func(context.Context, string, *toolloop.Loop) (spec.StageOutput, error) {
			t.Error("a worker ran")
			return spec.StageOutput{}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	for params, want := range map[string]string{
		`{"task":"look"}`: "name the targets or clusters",
		`{"task":"look","clusters":[{"context":"prdo"}]}`: `no kubeconfig context "prdo"; it has: prod, staging`,
		`{"task":"look","targets":["web-1"]}`:             "no model is configured for the technician-linux role",
	} {
		result, err := driver.Execute(t.Context(), ops.WorkerName, "", json.RawMessage(params), nil)
		if err != nil || !result.IsError || !strings.Contains(result.Text, want) {
			t.Errorf("%s: %+v, %v; want %q", params, result, err, want)
		}
	}
}
