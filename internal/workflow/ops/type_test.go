package ops_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/ops"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/remote/remotetest"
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
		Providers: map[string]spec.Provider{"ollama-cloud": {}},
		Roles:     map[spec.Role][]string{spec.Implementer: {"ollama-cloud/deepseek-v4.1-flash"}},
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
