package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

// strictDriver blocks every tool call, as a stage that allows nothing does.
type strictDriver struct{ opsDriver }

func (*strictDriver) OnToolCall(context.Context, adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	return &adapter.Block{Block: true, Reason: "not in this stage"}, nil
}

func TestEveryWorkflowBorrowsWhatTheOthersLend(t *testing.T) {
	for name, borrowed := range map[string]string{"coding": ops.TaskName, "ops": coding.TaskName} {
		typ, err := LookupType(name)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range typ.Describe(spec.ModelConfig{}).Tools {
			names = append(names, tool.Name)
		}
		for _, want := range []string{borrowed, rfc.Name} {
			if !slices.Contains(names, want) || !slices.Contains(typ.Tools, want) {
				t.Errorf("%s offers %v, without %s", name, names, want)
			}
		}
		if !strings.Contains(typ.Prompt.String(), "`"+rfc.Name+"` tool") {
			t.Errorf("the %s model is not told about the rfc tool", name)
		}
		if !strings.Contains(typ.Prompt.String(), borrowed) || !strings.Contains(typ.Description, "from here too") {
			t.Errorf("the %s model and the router are not told about %s", name, borrowed)
		}
	}
}

func TestABorrowedToolIgnoresTheStageAndGetsWhatTheSessionKnows(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var task string
	lent := adapter.Lending{Tool: func(adapter.Deps) adapter.Tool {
		return adapter.Tool{Spec: adapter.ToolSpec{Name: "lent"}, Run: func(_ context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct{ Task string }
			if err := json.Unmarshal(params, &args); err != nil {
				return adapter.ToolResult{}, err
			}
			task = args.Task
			return adapter.ToolResult{Text: "done"}, nil
		}}
	}}
	typ := routing.Borrowing(adapter.Type{
		Name: "strict", Title: "Strict",
		Describe: func(spec.ModelConfig) adapter.Description { return adapter.Description{} },
		New:      func(adapter.Deps) (adapter.Driver, error) { return &strictDriver{}, nil },
	}, []adapter.Lending{lent})
	fake := testkit.NewFakePorts(t.TempDir(), cwd)
	driver, err := typ.New(adapter.Deps{Host: fake})
	if err != nil {
		t.Fatal(err)
	}
	if block, _ := driver.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: "lent"}); block != nil {
		t.Fatalf("the stage rules of the borrowing type stopped a lent tool: %v", block)
	}
	if block, _ := driver.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: "edit"}); block == nil {
		t.Fatal("the borrowing type's own tools lost their stage rules")
	}
	if result, err := driver.Execute(t.Context(), "lent", "1", json.RawMessage(`{"task":"reset the test data"}`), nil); err != nil || result.Text != "done" {
		t.Fatalf("the lent tool ran: %+v, %v", result, err)
	}
	for _, want := range []string{"reset the test data", "<from-the-Strict-workflow>", "Project: " + cwd, "Dockerfile"} {
		if !strings.Contains(task, want) {
			t.Fatalf("the task lacks %q:\n%s", want, task)
		}
	}
}

func TestASwitchHandsOverTheProject(t *testing.T) {
	ops := withOpsType(t)
	f := newFixture(t, nil)
	cwd := f.host.opts.Cwd
	for name, text := range map[string]string{
		"Dockerfile":                "FROM scratch\n",
		"deploy/api.yaml":           "apiVersion: apps/v1\nkind: Deployment\n",
		"deploy/notes.yaml":         "just: yaml\n",
		"node_modules/x/Dockerfile": "FROM x\n",
	} {
		full := filepath.Join(cwd, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.host.Input(t.Context(), "/switch-workflow ops", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		_, started := ops.snapshot()
		return started == 1
	}, "the ops driver to start its session")
	sessions := f.fake.NewSessions()
	prompt := sessions[len(sessions)-1].Meta.Antigravity.SystemPrompt.Append
	for _, want := range []string{"<handover>", "Project: " + cwd, "Dockerfile", "deploy/api.yaml"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("the handover lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "notes.yaml") || strings.Contains(prompt, "node_modules") {
		t.Fatalf("the handover names files that do not ship the project:\n%s", prompt)
	}
}
