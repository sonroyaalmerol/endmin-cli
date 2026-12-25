package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/history"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/github"
	leasetools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/leases"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

// strictDriver blocks every tool call, as a stage that allows nothing does.
type strictDriver struct{ opsDriver }

func (*strictDriver) OnToolCall(context.Context, adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	return &adapter.Block{Block: true, Reason: "not in this stage"}, nil
}

func promptOf(typ adapter.Type, tool string) string {
	for _, offered := range typ.Describe(spec.ModelConfig{}).Tools {
		if offered.Name == tool {
			return offered.Prompt.String()
		}
	}
	return ""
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
		for _, want := range []string{borrowed, rfc.Name, history.Name} {
			if !slices.Contains(names, want) || !slices.Contains(typ.Tools, want) {
				t.Errorf("%s offers %v, without %s", name, names, want)
			}
		}
		for _, lent := range []string{rfc.Name, history.Name} {
			if !strings.Contains(promptOf(typ, lent), "`"+lent+"` tool") {
				t.Errorf("the %s model is not told about the %s tool", name, lent)
			}
		}
		if !strings.Contains(promptOf(typ, borrowed), borrowed) || !strings.Contains(typ.Description, "from here too") {
			t.Errorf("the %s model and the router are not told about %s", name, borrowed)
		}
	}
}

func TestLentToolPromptsAppearOnceInEachMode(t *testing.T) {
	shared := []string{history.Name, github.Name}
	deferred := []string{rfc.Name, preview.Name, leasetools.StartName}
	modes := []struct {
		name    string
		mutate  func(*Options)
		session spec.NewSessionSpec
		tools   []string
	}{
		{"coding", nil, stageSpec(t, workflow.StageExecute), append([]string{call.Name, ops.TaskName}, shared...)},
		{"ops", opsLead, spec.NewSessionSpec{}, append([]string{call.Name, coding.TaskName}, shared...)},
		{"home", atHome, spec.NewSessionSpec{}, append([]string{coding.TaskName, ops.TaskName}, shared...)},
	}
	for _, mode := range modes {
		f := newFixture(t, mode.mutate)
		if _, err := f.host.NewSession(t.Context(), mode.session); err != nil {
			t.Fatal(err)
		}
		system := lastSystemPrompt(f)
		described := f.host.describe().Tools
		for _, name := range mode.tools {
			i := slices.IndexFunc(described, func(s adapter.ToolSpec) bool { return s.Name == name })
			if i < 0 {
				t.Fatalf("the %s mode does not offer %s", mode.name, name)
			}
			text := described[i].Prompt.String()
			if text == "" {
				t.Fatalf("the %s mode's %s tool has no prompt, so the model is not told when to call it", mode.name, name)
			}
			if got := strings.Count(system, text); got != 1 {
				t.Errorf("the %s prompt carries the %s tool's prompt %d times, want once", mode.name, name, got)
			}
		}
		for _, name := range deferred {
			i := slices.IndexFunc(described, func(s adapter.ToolSpec) bool { return s.Name == name })
			if i < 0 || !described[i].Deferred || described[i].Prompt.String() == "" {
				t.Fatalf("the %s mode does not offer %s as a deferred tool with a prompt", mode.name, name)
			}
			if got := strings.Count(system, described[i].Prompt.String()); got != 0 {
				t.Errorf("the %s prompt carries the %s tool's prompt %d times, want none: load_tool gives it", mode.name, name, got)
			}
		}
	}
}

func TestHomeOffersWorkflowStartWithoutAPrompt(t *testing.T) {
	f := newFixture(t, atHome)
	if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{}); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(f.host.describe().Tools, func(s adapter.ToolSpec) bool { return s.Name == call.Name })
	if i < 0 {
		t.Fatalf("home does not offer %s", call.Name)
	}
	if text := f.host.describe().Tools[i].Prompt.String(); text != "" {
		t.Fatalf("home carries a %s prompt %q, want none: home is the router, so it lists no workflows to call", call.Name, text)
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
