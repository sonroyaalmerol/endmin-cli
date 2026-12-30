package coding

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
)

var Inventory = (Deps).inventory

var WalkImplementer = (*ImplementWorker).Walk

func TestImplementerGetsEveryCodeGraphTool(t *testing.T) {
	tools := implementerTools(t.TempDir(), nil, nil)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	for _, want := range []string{ToolGetSymbols, ToolCodeSymbols, ToolCodeDefinition, ToolCodeCallers, ToolCodeCallees, ToolCodeImpact, ToolCodeDependency, ToolCodeLeftovers} {
		if !slices.Contains(names, want) {
			t.Fatalf("implementer tools = %v lack %q; every code graph tool must be offered", names, want)
		}
	}
}

func TestFeedSummaryClipsLongDetail(t *testing.T) {
	long := fmt.Sprintf("%0400d", 0)
	got := feedSummary(errors.New(long), adapter.Result{})
	if got == "failed"+": "+long {
		t.Fatalf("detail was not clipped: %d chars", len(got))
	}
	if len([]rune(got)) > 200 {
		t.Fatalf("clipped summary = %d runes", len([]rune(got)))
	}
}

func TestDepsMountIsScopedToTheRun(t *testing.T) {
	agentDir := t.TempDir()
	store, err := workflow.Open(agentDir, Contracts())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	deps := Deps{Store: store}
	if deps.mount("") != nil {
		t.Fatal("a mount without a run id must be absent")
	}
	id := "run-abc123"
	other := "run-other1"
	for path, body := range map[string]string{
		filepath.Join(store.RunDir(id), "task.md"):         "alpha\n",
		filepath.Join(store.RunDir(other), "task.md"):      "omega\n",
		filepath.Join(store.RunDir(other), "cwd.txt"):      t.TempDir(),
		filepath.Join(store.Workspace(), "stages", "x.md"): "contract\n",
	} {
		if err := store.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mount := deps.mount(id)
	if mount == nil || mount.Prefix != store.RunDir(id) {
		t.Fatalf("mount = %+v, want the run directory %q", mount, store.RunDir(id))
	}
	data, err := fs.ReadFile(mount.FS, "task.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\n" {
		t.Fatalf("mounted task = %q", data)
	}
	for _, name := range []string{"../" + other + "/task.md", "../stages/x.md", "../../workflow-store.db"} {
		if _, err := fs.ReadFile(mount.FS, name); err == nil {
			t.Fatalf("the run mount served %q", name)
		}
	}
}

// TestWorkerToolsReadMemoryButNeverWriteIt guards the delegated-pass contract:
// scouts and implementers get a read-only tool set and the bounded memory slice,
// so a worker can never curate persistent memory.
func TestWorkerToolsReadMemoryButNeverWriteIt(t *testing.T) {
	agentDir := t.TempDir()
	store, err := memory.Open(t.Context(), agentDir, memory.RepoIdentity{ID: "testrepo01", CanonicalRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SetInstructions(memory.ScopeRepo, "Always run gofmt."); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRule(memory.ScopeRepo, memory.Rule{Name: "tests", Globs: []string{"**/*_test.go"}, Content: "table tests only"}); err != nil {
		t.Fatal(err)
	}

	tools := implementerTools(t.TempDir(), store, nil)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if !slices.Contains(names, memorytool.StateName) {
		t.Fatalf("implementer tools = %v, want the memory reader", names)
	}
	if slices.Contains(names, memorytool.CommitName) {
		t.Fatalf("implementer tools = %v, want no artifact commit", names)
	}
	// A nil store leaves the tool set untouched.
	for _, tool := range implementerTools(t.TempDir(), nil, nil) {
		if tool.Name == memorytool.StateName {
			t.Fatal("a pass without a store must not advertise memory tools")
		}
	}

	block := workerMemoryBlock(store, []string{"internal/endmin/store_test.go"})
	if !strings.Contains(block, "table tests only") {
		t.Fatalf("worker block = %q, want the matching rule", block)
	}
	if !strings.Contains(block, "<persistent-memory>") || len(block) > memory.BudgetWorker {
		t.Fatalf("worker block = %d bytes, want a bounded <persistent-memory> block", len(block))
	}
	if other := workerMemoryBlock(store, []string{"internal/endmin/store.go"}); strings.Contains(other, "table tests only") {
		t.Fatalf("a non-matching pass must not get the rule: %q", other)
	}
}
