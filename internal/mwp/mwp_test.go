package mwp_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/mwp"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/ports/portstest"
)

func TestFacadeBuildsEngine(t *testing.T) {
	host := portstest.New(t.TempDir(), t.TempDir())
	var _ mwp.Host = host
	var runner mwp.Runner = mwp.ExecRunner{}
	var doer mwp.Doer = mwp.DefaultDoer()
	var _ mwp.ModelConfig
	var _ mwp.Block
	var _ mwp.MCPHandler
	eng := mwp.New(host, runner, doer, mwp.Config{AgentDir: host.AgentDir(), Endpoints: mwp.DefaultEndpoints()})
	if eng == nil {
		t.Fatal("engine is nil")
	}
	desc := eng.Describe()
	if len(desc.Tools) == 0 || len(desc.Commands) == 0 {
		t.Fatalf("description tools=%d commands=%d", len(desc.Tools), len(desc.Commands))
	}
	if mwp.ToolMWPStart != "mwp_start" || mwp.ToolAgyWorkerName != "agy_worker" {
		t.Fatalf("unexpected constants %q %q", mwp.ToolMWPStart, mwp.ToolAgyWorkerName)
	}
}
