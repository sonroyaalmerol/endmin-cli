package coding

import (
	"context"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/modelio"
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
	t.Cleanup(func() { _ = driver.Close() })
	if got := driver.(*Engine).discover.deps.client().Gate; got != hideValue {
		t.Fatalf("the workers' model client has gate %v", got)
	}
}

// An agy worker is a process of its own, so its prompt is all the harness
// gives it.
func TestAnAgentWorkersPromptIsScreened(t *testing.T) {
	runner := &promptRunner{}
	cfg := WorkerConfig{Models: testkit.TestPrefs(), ToModel: hideValue}
	if _, err := RunImplementer(t.Context(), runner, cfg, nil, ImplementInput{Key: "antigravity/gemini-4-carbon-medium", Prompt: "use s3cret-value", Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if len(runner.args) == 0 {
		t.Fatal("no worker was started")
	}
	for _, arg := range runner.args {
		if strings.Contains(arg, "s3cret-value") {
			t.Fatalf("the worker was started with %q", arg)
		}
	}
}

type promptRunner struct{ args []string }

func (r *promptRunner) Run(_ context.Context, _ string, args []string, _ RunOpts, _ func(string)) (Result, error) {
	r.args = append(r.args, args...)
	return Result{Stdout: `{"event":"result","result":{"status":"SUCCESS","response":"## Changes\nnone\n\n## Checks\nnone\n\nOUTCOME: done"}}`}, nil
}
