package coding_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestMemoryToolsReadAndWriteTheStore(t *testing.T) {
	e := newEnv(t)

	res, err := e.execute(coding.ToolMemoryWrite, `{"scope":"repo","target":"instructions","payload":"Always run gofmt."}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "instructions") {
		t.Fatalf("write instructions = %+v", res)
	}

	res, err = e.execute(coding.ToolMemoryRead, `{"scope":"repo","target":"instructions"}`)
	must(t, err)
	if res.Text != "Always run gofmt." {
		t.Fatalf("read instructions = %q", res.Text)
	}

	res, err = e.execute(coding.ToolMemoryWrite, `{"scope":"repo","target":"rule","payload":{"name":"tests","globs":["**/*_test.go"],"content":"table tests only"}}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("write rule = %+v", res)
	}
	res, err = e.execute(coding.ToolMemoryRead, `{"scope":"repo","target":"rules"}`)
	must(t, err)
	if !strings.Contains(res.Text, "tests (**/*_test.go): table tests only") {
		t.Fatalf("read rules = %q", res.Text)
	}

	res, err = e.execute(coding.ToolMemoryWrite, `{"scope":"repo","target":"topic","payload":{"slug":"Retry Loop","title":"Retry loop","content":"Bound the retry count."}}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("write topic = %+v", res)
	}
	res, err = e.execute(coding.ToolMemoryRead, `{"scope":"repo","target":"index"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry-loop") {
		t.Fatalf("read index = %q, want the slug", res.Text)
	}
	res, err = e.execute(coding.ToolMemoryRead, `{"scope":"repo","target":"topic","topic":"retry-loop"}`)
	must(t, err)
	if !strings.Contains(res.Text, "Bound the retry count.") {
		t.Fatalf("read topic = %q", res.Text)
	}
	// Deleting removes both the topic and its index line.
	res, err = e.execute(coding.ToolMemoryWrite, `{"scope":"repo","target":"topic","op":"delete","payload":{"slug":"retry-loop"}}`)
	must(t, err)
	if res.IsError {
		t.Fatalf("delete topic = %+v", res)
	}
	res, err = e.execute(coding.ToolMemoryRead, `{"scope":"repo","target":"index"}`)
	must(t, err)
	if strings.Contains(res.Text, "retry-loop") {
		t.Fatalf("index still lists the deleted topic: %q", res.Text)
	}
}

func TestMemoryToolsRejectBadArguments(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		tool string
		args string
		want string
	}{
		{coding.ToolMemoryRead, `{"scope":"global","target":"index"}`, coding.ErrMemoryScope},
		{coding.ToolMemoryRead, `{"scope":"repo","target":"everything"}`, coding.ErrMemoryTarget},
		{coding.ToolMemoryRead, `{"scope":"repo","target":"topic"}`, coding.ErrMemoryTopicSlug},
		{coding.ToolMemoryRead, `{"scope":"repo","target":"topic","topic":"missing"}`, `no repo topic named "missing"`},
		{coding.ToolMemoryWrite, `{"scope":"repo","target":"index","payload":"x"}`, coding.ErrMemoryTarget},
		{coding.ToolMemoryWrite, `{"scope":"repo","target":"topic","op":"append","payload":{"slug":"x"}}`, coding.ErrMemoryOp},
		{coding.ToolMemoryWrite, `{"scope":"repo","target":"rule","payload":{"name":"x","content":"` + strings.Repeat("a", memory.MaxRuleContentBytes+1) + `"}}`, "larger than"},
	}
	for _, tc := range cases {
		res, err := e.execute(tc.tool, tc.args)
		text := ""
		switch {
		case err != nil:
			text = err.Error()
		case res.IsError:
			text = res.Text
		default:
			t.Fatalf("%s %s must fail, got %+v", tc.tool, tc.args, res)
		}
		if !strings.Contains(text, tc.want) {
			t.Fatalf("%s error = %q, want it to hold %q", tc.tool, text, tc.want)
		}
	}
}

// TestMemoryStageToolsKeepWritesInExecute pins the stage matrix the workflow
// relies on: every stage can read memory, only Execute can write it.
func TestMemoryStageToolsKeepWritesInExecute(t *testing.T) {
	readable := []int{0, 1, 2, 3}
	for _, stage := range readable {
		tools := coding.StageTools(stage)
		if !slices.Contains(tools, coding.ToolMemoryRead) {
			t.Fatalf("stage %d tools = %v, want memory_read", stage, tools)
		}
		writable := slices.Contains(tools, coding.ToolMemoryWrite)
		if writable != (stage == 3) {
			t.Fatalf("stage %d memory_write = %v, want it only in Execute", stage, writable)
		}
	}
}

// TestMemoryToolsNeverWriteIntoTheRepository guards the strict divergence at the
// engine boundary: memory writes land in the agent directory only.
func TestMemoryToolsNeverWriteIntoTheRepository(t *testing.T) {
	e := newEnv(t)
	before := snapshotTree(t, e.project)
	_, err := e.execute(coding.ToolMemoryWrite, `{"scope":"repo","target":"rule","payload":{"name":"style","content":"small diffs"}}`)
	must(t, err)
	_, err = e.execute(coding.ToolMemoryWrite, `{"scope":"user","target":"instructions","payload":"be terse"}`)
	must(t, err)
	if after := snapshotTree(t, e.project); !slices.Equal(before, after) {
		t.Fatalf("memory writes touched the repository: before %v after %v", before, after)
	}
	if _, err := os.Stat(filepath.Join(e.agentDir, memory.DBName)); err != nil {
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
