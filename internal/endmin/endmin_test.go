package endmin_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
)

func TestFacadeBuildsEngine(t *testing.T) {
	host := portstest.New(t.TempDir(), t.TempDir())
	var _ endmin.Host = host
	var runner endmin.Runner = endmin.ExecRunner{}
	var doer endmin.Doer = endmin.DefaultDoer()
	var _ endmin.ModelConfig
	var _ endmin.Block
	var _ endmin.MCPHandler
	eng := endmin.New(host, runner, doer, endmin.Config{AgentDir: host.AgentDir(), Endpoints: endmin.DefaultEndpoints()})
	if eng == nil {
		t.Fatal("engine is nil")
	}
	desc := eng.Describe()
	if len(desc.Tools) == 0 || len(desc.Commands) == 0 {
		t.Fatalf("description tools=%d commands=%d", len(desc.Tools), len(desc.Commands))
	}
	if endmin.ToolWorkflowStart != "workflow_start" || endmin.ToolDiscoverWorkerName != "discover_worker" {
		t.Fatalf("unexpected constants %q %q", endmin.ToolWorkflowStart, endmin.ToolDiscoverWorkerName)
	}
}
