package ops_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/command/remote/remotetest"
	"github.com/sonroyaalmerol/endmin-cli/internal/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

func names(desc adapter.Description) []string {
	var out []string
	for _, tool := range desc.Tools {
		out = append(out, tool.Name)
	}
	return out
}

func TestThePrimaryModelDelegatesWhenAWorkerIsConfigured(t *testing.T) {
	withWorker := spec.ModelConfig{
		Roles: map[spec.Role][]string{spec.Implementer: {"ollama-cloud/deepseek-v4.1-flash"}},
	}
	typ := ops.Type()
	primary := names(typ.Describe(withWorker))
	if want := []string{"ops_worker", "ops_targets", "ops_manual", "change_plan", "secret_request"}; !slices.Equal(primary, want) {
		t.Fatalf("with a worker the primary model gets %v, want %v", primary, want)
	}
	alone := names(typ.Describe(spec.ModelConfig{}))
	if want := []string{"ops_targets", "ops_manual", "ops_exec", "kubectl_read", "http_check", "net_check", "change_plan", "secret_request"}; !slices.Equal(alone, want) {
		t.Fatalf("without a worker the primary model gets %v, want %v", alone, want)
	}
	for _, name := range append(primary, alone...) {
		if !slices.Contains(typ.Tools, name) {
			t.Errorf("the host does not serve %s", name)
		}
	}
}

func TestOpsSessionsRefuseTheAgentsOwnShellAndEdits(t *testing.T) {
	driver, err := ops.New(adapter.Deps{Runner: &remotetest.Host{}, Vault: remotetest.NewVault(nil)})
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
		Runner: &remotetest.Host{},
		Vault:  remotetest.NewVault(nil),
		ToModel: modelio.NewGate(modelio.Func(func(_ context.Context, in modelio.Input) string {
			return strings.ReplaceAll(in.Text, "s3cret-value", "{{secret:x}}")
		})),
		Models: spec.ModelConfig{
			Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, APIKeyEnv: "OPS_TEST_KEY", Tools: spec.BoolPtr(true)}},
			Roles:     map[spec.Role][]string{spec.Implementer: {"test/worker"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := driver.Execute(t.Context(), ops.WorkerName, "", json.RawMessage(`{"task":"log in with s3cret-value"}`), nil)
	if err != nil || result.IsError {
		t.Fatalf("%+v, %v", result, err)
	}
	if strings.Contains(body, "s3cret-value") || !strings.Contains(body, "{{secret:x}}") {
		t.Fatalf("the worker was sent %s", body)
	}
}
