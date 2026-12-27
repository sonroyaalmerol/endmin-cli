package coding

import (
	"context"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

var hideValue = modelio.NewGate(modelio.Func(func(_ context.Context, in modelio.Input) string {
	return strings.ReplaceAll(in.Text, "s3cret-value", "{{secret:x}}")
}))

func TestWorkersGetTheSessionsGate(t *testing.T) {
	driver, err := Type().New(adapter.Deps{Host: testkit.NewFakePorts("", ""), AgentDir: t.TempDir(), ToModel: hideValue})
	if err != nil {
		t.Fatal(err)
	}
	engine := driver.(*Engine)
	closeAtCleanup(t, engine)
	if got := engine.discover.deps.client().Gate; got != hideValue {
		t.Fatalf("the workers' model client has gate %v", got)
	}
}

func closeAtCleanup(t *testing.T, engine *Engine) {
	t.Helper()
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	})
}
