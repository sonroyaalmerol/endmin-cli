package engine_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/assets"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

var contractBacktick = regexp.MustCompile("`([^`]+)`")

func stageToolUniverse() map[string]bool {
	all, _ := engine.ToolSets(engine.Describe(modelconfig.Config{}))
	all = append(all, engine.NativeTools...)
	all = append(all, engine.ResearchWebTools...)
	all = append(all, engine.ResearchListTools...)
	universe := make(map[string]bool, len(all))
	for _, name := range all {
		universe[name] = true
	}
	return universe
}

func completeToolSet(t *testing.T) []string {
	t.Helper()
	universe := stageToolUniverse()
	all := make([]string, 0, len(universe))
	for name := range universe {
		all = append(all, name)
	}
	slices.Sort(all)
	return all
}

func expectStageContractTools(t *testing.T, e *env, stage int, universe map[string]bool) {
	t.Helper()
	data, err := fs.ReadFile(assets.Files(), "workflows/endmin/stages/"+workflow.Stages[stage].Folder+"/CONTEXT.md")
	if err != nil {
		t.Fatalf("read stage %d contract: %v", stage, err)
	}
	active := make(map[string]bool)
	for _, name := range e.activeTools() {
		active[name] = true
	}
	found := 0
	for _, match := range contractBacktick.FindAllStringSubmatch(string(data), -1) {
		name := match[1]
		if !universe[name] {
			continue
		}
		found++
		if active[name] {
			continue
		}
		t.Errorf("stage %s contract names %q but the active tools %v lack it", workflow.Stages[stage].Label, name, e.activeTools())
	}
	if found == 0 {
		t.Fatalf("stage %s contract names no known tools", workflow.Stages[stage].Label)
	}
}

func TestStageContractsNameActiveTools(t *testing.T) {
	e := newEnv(t)
	universe := stageToolUniverse()
	e.fake.SetAllTools(completeToolSet(t))
	id := e.startResearch(startPrompt)
	must(t, e.store.WriteFile(filepath.Join(e.store.RunDir(id), "knowledge", "index.md"), []byte("# Knowledge\n"), 0o600))
	expectStageContractTools(t, e, workflow.StageResearch, universe)
	for stage := workflow.StageDesign; stage <= workflow.StageExecute; stage++ {
		e.advanceWithReceipt("advance")
		e.nextAuto()
		e.beginStage()
		if got := e.marker().Stage; got != stage {
			t.Fatalf("marker stage = %d, want %d", got, stage)
		}
		expectStageContractTools(t, e, stage, universe)
	}
}

func TestExecuteStageToolsAfterRestrictedStages(t *testing.T) {
	e := newEnv(t)
	e.fake.SetAllTools(completeToolSet(t))
	id := e.startResearch(startPrompt)
	must(t, e.store.WriteFile(filepath.Join(e.store.RunDir(id), "knowledge", "index.md"), []byte("# Knowledge\n"), 0o600))
	e.advanceTo(workflow.StageExecute)
	active := e.activeTools()
	for _, want := range []string{"bash", "read_file", "glob_files", "grep_search", "implement_worker"} {
		if !slices.Contains(active, want) {
			t.Fatalf("Execute active tools %v lack %q", active, want)
		}
	}
	if slices.Contains(active, engine.ToolWorkflowStart) {
		t.Fatalf("Execute active tools %v include %q", active, engine.ToolWorkflowStart)
	}
}

func TestDesignGrepSearchReadsProjectAndExternalPaths(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	outside := t.TempDir()
	unrelated := t.TempDir()
	for _, dir := range []string{outside, unrelated} {
		if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "nested", "notes.md"), []byte("# Notes\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	must(t, e.store.WriteFile(filepath.Join(e.store.RunDir(id), "task.md"), []byte(startPrompt+"\n"), 0o600))
	e.advanceTo(workflow.StageDesign)
	if marker := e.marker(); marker.Stage != workflow.StageDesign {
		t.Fatalf("marker = %+v, want Design", marker)
	}
	cases := []struct {
		name string
		path any
		want string
	}{
		{"project root", "", ""},
		{"project source", filepath.Join(e.project, "retry.go"), ""},
		{"external directory", outside, ""},
		{"external file below it", filepath.Join(outside, "nested", "notes.md"), ""},
		{"unrelated external directory", unrelated, ""},
		{"unrelated external file", filepath.Join(unrelated, "nested", "notes.md"), ""},
		{"endmin workspace", e.store.Workspace(), workflow.ErrReadStageBlocked},
		{"non-string path", 42, workflow.ErrPreExecuteToolBlocked},
	}
	for _, tc := range cases {
		input := map[string]any{"pattern": "package"}
		if tc.path != nil {
			input["path"] = tc.path
		} else {
			delete(input, "path")
		}
		block, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: "grep_search", Input: input})
		if tc.want == "" {
			if block != nil {
				t.Fatalf("%s: block = %+v, want none", tc.name, block)
			}
			continue
		}
		if block == nil || !block.Block || !strings.HasPrefix(block.Reason, tc.want) {
			t.Fatalf("%s: block = %+v, want %q", tc.name, block, tc.want)
		}
	}
}
