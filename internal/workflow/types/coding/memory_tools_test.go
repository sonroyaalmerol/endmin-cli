package coding_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestMemoryToolsReadAndWriteTheStore(t *testing.T) {
	e := newEnv(t)

	must(t, e.memory.SetInstructions(memory.ScopeRepo, "Always run gofmt."))
	// They are the user's own.
	if _, err := e.execute(memorytool.StateName, `{"op":"set","bucket":"instruction","value":"anything goes"}`); err == nil || !strings.Contains(err.Error(), memorytool.ErrInstructions) {
		t.Fatalf("a model could replace the instructions: %v", err)
	}

	res, err := e.execute(memorytool.StateName, `{"op":"get","bucket":"instruction"}`)
	must(t, err)
	if res.Text != "Always run gofmt." {
		t.Fatalf("read instructions = %q", res.Text)
	}

	res, err = e.execute(memorytool.StateName, `{"op":"set","bucket":"rule","key":"tests","value":{"category":"code","globs":["**/*_test.go"],"content":"table tests only"}}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("write rule = %+v", res)
	}
	res, err = e.execute(memorytool.StateName, `{"op":"list","bucket":"rule"}`)
	must(t, err)
	if !strings.Contains(res.Text, "tests (**/*_test.go): table tests only") {
		t.Fatalf("read rules = %q", res.Text)
	}

	res, err = e.execute(memorytool.StateName, `{"op":"set","bucket":"topic","key":"Retry Loop","value":{"title":"Retry loop","content":"Bound the retry count."}}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("write topic = %+v", res)
	}
	res, err = e.execute(memorytool.StateName, `{"op":"list","bucket":"topic"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry-loop") {
		t.Fatalf("read index = %q, want the slug", res.Text)
	}
	res, err = e.execute(memorytool.StateName, `{"op":"get","bucket":"topic","key":"retry-loop"}`)
	must(t, err)
	if !strings.Contains(res.Text, "Bound the retry count.") {
		t.Fatalf("read topic = %q", res.Text)
	}
	// Deleting removes both the topic and its index line.
	res, err = e.execute(memorytool.StateName, `{"op":"delete","bucket":"topic","key":"retry-loop"}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("delete topic = %+v", res)
	}
	res, err = e.execute(memorytool.StateName, `{"op":"list","bucket":"topic"}`)
	must(t, err)
	if strings.Contains(res.Text, "retry-loop") {
		t.Fatalf("index still lists the deleted topic: %q", res.Text)
	}
}

func TestMemoryStateTakesAValueEncodedInAString(t *testing.T) {
	e := newEnv(t)
	for _, args := range []string{
		`{"op":"set","bucket":"topic","key":"hindsight-engine","value":"{\"title\": \"Hindsight\", \"content\": \"Rules load disabled.\"}"}`,
		`{"op":"set","bucket":"rule","key":"layout","value":"{\"category\": \"code\", \"content\": \"Nest packages.\"}"}`,
	} {
		_, err := e.execute(memorytool.StateName, args)
		must(t, err)
	}
	res, err := e.execute(memorytool.StateName, `{"op":"list","bucket":"topic"}`)
	must(t, err)
	if !strings.Contains(res.Text, "hindsight-engine") {
		t.Fatalf("index = %q, want the topic", res.Text)
	}
}

func TestMemoryToolsRejectBadArguments(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		args string
		want string
	}{
		{`{"op":"get","scope":"global","bucket":"topic","key":"x"}`, memorytool.ErrScope},
		{`{"op":"get","bucket":"everything","key":"x"}`, memorytool.ErrBucket},
		{`{"op":"get","bucket":"topic"}`, memorytool.ErrKey},
		{`{"op":"get","bucket":"topic","key":"missing"}`, `no repo topic named "missing"`},
		{`{"op":"append","bucket":"topic","key":"x"}`, memorytool.ErrOp},
		{`{"op":"set","bucket":"topic","key":"x","value":"not json"}`, memorytool.ErrTopicPayload},
		{`{"op":"set","bucket":"rule","key":"x","value":"not json"}`, memorytool.ErrRulePayload},
		{`{"op":"set","bucket":"rule","key":"x","value":{"content":"c"}}`, memorytool.ErrCategory},
		{`{"op":"set","bucket":"rule","key":"x","value":{"category":"code","content":"` + strings.Repeat("a", memory.MaxRuleContentBytes+1) + `"}}`, "larger than"},
	}
	for _, tc := range cases {
		_, err := e.execute(memorytool.StateName, tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s error = %v, want it to hold %q", tc.args, err, tc.want)
		}
	}
}

func TestEveryStageReadsAndWritesMemory(t *testing.T) {
	for _, stage := range []int{workflow.StageResearch, workflow.StagePlan, workflow.StageExecute} {
		tools := coding.StageTools(stage)
		for _, spec := range memorytool.Specs() {
			if !slices.Contains(tools, spec.Name) {
				t.Errorf("stage %d tools = %v, want %s", stage, tools, spec.Name)
			}
		}
	}
}

// TestMemoryToolsNeverWriteIntoTheRepository guards the strict divergence at the
// engine boundary: memory writes land in the agent directory only.
func TestMemoryToolsNeverWriteIntoTheRepository(t *testing.T) {
	e := newEnv(t)
	before := snapshotTree(t, e.project)
	_, err := e.execute(memorytool.StateName, `{"op":"set","bucket":"rule","key":"style","value":{"category":"code","content":"small diffs"}}`)
	must(t, err)
	_, err = e.execute(memorytool.StateName, `{"op":"set","scope":"user","bucket":"rule","key":"terse","value":{"category":"workflow","content":"be terse"}}`)
	must(t, err)
	if after := snapshotTree(t, e.project); !slices.Equal(before, after) {
		t.Fatalf("memory writes touched the repository: before %v after %v", before, after)
	}
	if _, err := os.Stat(filepath.Join(e.agentDir, "storage", "state.db")); err != nil {
		t.Fatalf("the store is not in the agent directory: %v", err)
	}
}

// snapshotTree lists every path under root, so a test can prove a tool wrote
// nothing into the project.
func snapshotTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		out = append(out, fmt.Sprintf("%s:%v", path, entry.IsDir()))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}
