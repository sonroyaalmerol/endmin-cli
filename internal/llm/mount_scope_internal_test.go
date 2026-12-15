package llm

import (
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestRunMountIsScopedToOneRun(t *testing.T) {
	agentDir := t.TempDir()
	prefix := filepath.Join(agentDir, "workflows", "workflow")
	db, err := base.OpenDB(filepath.Join(agentDir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fsys, err := workflow.NewVFS(db, prefix, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(prefix, "runs", "run-aaaaaa")
	other := filepath.Join(prefix, "runs", "run-bbbbbb")
	for path, body := range map[string]string{
		filepath.Join(run, "task.md"):                                "alpha\n",
		filepath.Join(run, "01_research", "output", "research.md"):   "alpha findings\n",
		filepath.Join(other, "task.md"):                              "omega secret\n",
		filepath.Join(other, "01_research", "output", "research.md"): "omega findings\n",
	} {
		if err := fsys.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sub, err := fs.Sub(fsys, "runs/run-aaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	workspace := workspace{root: project}.withMount(WithMount(run, sub))
	ctx := context.Background()

	read := readFileTool(workspace)
	path := filepath.Join(run, "task.md")
	text, err := read.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(path)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "alpha") {
		t.Fatalf("mounted read = %q", text)
	}
	otherPath := filepath.Join(other, "task.md")
	if _, err := read.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(otherPath)+`}`)); err == nil {
		t.Fatal("the run mount must not reach another run")
	}
	escape := filepath.Join(run, "task.md") + "/../../run-bbbbbb/task.md"
	if _, err := read.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(escape)+`}`)); err == nil {
		t.Fatal("the run mount must not escape through ..")
	}
	relative := filepath.Join(run, "..", "run-bbbbbb", "task.md")
	if _, err := read.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(relative)+`"}`)); err == nil {
		t.Fatal("the run mount must not reach a sibling run")
	}

	grep := grepSearchTool(workspace)
	text, err = grep.Run(ctx, json.RawMessage(`{"pattern":"alpha|omega","path":`+strconvQuote(run)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "task.md:1:alpha") || !strings.Contains(text, "research.md:1:alpha findings") {
		t.Fatalf("mounted grep = %q", text)
	}
	if strings.Contains(text, "omega") {
		t.Fatalf("mounted grep leaked another run: %q", text)
	}

	list := listTool(workspace)
	text, err = list.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(run)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "task.md") || !strings.Contains(text, "01_research/") {
		t.Fatalf("mounted ls = %q", text)
	}
	if _, err := list.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(other)+`}`)); err == nil {
		t.Fatal("the run mount must not list another run")
	}
}

func strconvQuote(text string) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		return `""`
	}
	return string(encoded)
}
