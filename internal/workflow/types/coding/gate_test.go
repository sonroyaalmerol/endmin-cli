package coding

import (
	"context"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

var hideValue = modelio.NewGate(modelio.Func(func(_ context.Context, in modelio.Input) string {
	return strings.ReplaceAll(in.Text, "s3cret-value", "{{secret:x}}")
}))

func TestWorkersGetTheSessionsGate(t *testing.T) {
	driver, err := Type().New(adapter.Deps{Host: testkit.NewFakePorts("", ""), AgentDir: t.TempDir(), ToModel: hideValue})
	must.OK(t, err)
	engine := driver.(*Engine)
	closeAtCleanup(t, engine)
	must.Equal(t, engine.discover.deps.client().Gate, hideValue)
}

func closeAtCleanup(t *testing.T, engine *Engine) {
	t.Helper()
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	})
}
