package toolloop_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

const jobFile = "package jobs\n\n// Run starts a job stream.\nfunc Run(s *JobStream) error {\n\tif s == nil {\n\t\treturn errNil\n\t}\n\treturn s.start()\n}\n"

// conversation is a model with the tools of a project.
type conversation struct {
	t     *testing.T
	root  string
	ctx   context.Context
	tools map[string]toolloop.Tool
}

func converse(t *testing.T) *conversation {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	list, err := toolloop.WorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	c := &conversation{t: t, root: root, tools: map[string]toolloop.Tool{}, ctx: edit.With(t.Context(), edit.New(glossary.Names{Root: root}))}
	for _, tool := range list {
		c.tools[tool.Name] = tool
	}
	c.behind("jobs.go", jobFile)
	if _, err := c.call(toolloop.ReadFileToolName, map[string]any{"path": "jobs.go"}); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *conversation) call(tool string, args map[string]any) (string, error) {
	c.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.tools[tool].Run(c.ctx, raw)
}

// behind changes a file without the model hearing of it.
func (c *conversation) behind(name, text string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.root, name), []byte(text), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *conversation) file() string {
	c.t.Helper()
	data, err := os.ReadFile(filepath.Join(c.root, "jobs.go"))
	if err != nil {
		c.t.Fatal(err)
	}
	return string(data)
}

func TestAnEditWithOldNamesIsDoneWithTheNewOnes(t *testing.T) {
	c := converse(t)
	g := &glossary.Glossary{}
	if _, err := g.Define(glossary.Term{Canonical: "work stream", Aliases: []string{"job stream"}}); err != nil {
		t.Fatal(err)
	}
	if err := g.Save(c.root); err != nil {
		t.Fatal(err)
	}
	c.behind("jobs.go", strings.NewReplacer("JobStream", "WorkStream", "job stream", "work stream").Replace(jobFile))
	out, err := c.call(toolloop.EditFileToolName, map[string]any{"path": "jobs.go", "old": "func Run(s *JobStream) error {", "new": "func Run(ctx context.Context, s *JobStream) error {"})
	if err != nil || !strings.Contains(out, "JobStream is WorkStream") {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(c.file(), "func Run(ctx context.Context, s *WorkStream) error {") {
		t.Fatalf("file:\n%s", c.file())
	}
	// Prose with the old term, from the version it saw.
	if _, err := c.call(toolloop.EditFileToolName, map[string]any{"path": "jobs.go", "old": "// Run starts a job stream.\n", "new": "// Run starts a job stream.\n// It returns at once.\n"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.file(), "// Run starts a work stream.\n// It returns at once.\nfunc Run") {
		t.Fatalf("file:\n%s", c.file())
	}
	if out, err := c.call(toolloop.GrepSearchToolName, map[string]any{"pattern": "JobStream"}); err != nil || !strings.Contains(out, "JobStream is WorkStream") {
		t.Fatalf("the search does not say what it is called now: %v\n%s", err, out)
	}
}

func TestEditsMergeWithWhatHappenedMeanwhile(t *testing.T) {
	c := converse(t)
	c.behind("jobs.go", strings.Replace(jobFile, "errNil", "ErrNil", 1))
	out, err := c.call(toolloop.EditFileToolName, map[string]any{"path": "jobs.go", "old": "\t\treturn errNil\n\t}\n\treturn s.start()", "new": "\t\treturn errNil\n\t}\n\tlog(s)\n\treturn s.start()"})
	if err != nil || !strings.Contains(out, "merged") || !strings.Contains(c.file(), "return ErrNil\n\t}\n\tlog(s)\n") {
		t.Fatalf("%v\n%s\n%s", err, out, c.file())
	}

	// In the very words it edits: nothing is written, and the error is enough
	// to go on from.
	before := c.file()
	_, err = c.call(toolloop.EditFileToolName, map[string]any{"path": "jobs.go", "old": "return errNil", "new": "return errMissing"})
	if err == nil || !strings.Contains(err.Error(), "return ErrNil") || c.file() != before {
		t.Fatalf("%v\n%s", err, c.file())
	}
	if _, err := c.call(toolloop.EditFileToolName, map[string]any{"path": "jobs.go", "old": "return ErrNil", "new": "return errMissing"}); err != nil {
		t.Fatal(err)
	}
}

func TestAWholeFileDoesNotUndoWhatHappenedMeanwhile(t *testing.T) {
	c := converse(t)
	c.behind("jobs.go", strings.Replace(jobFile, "package jobs\n", "// Package jobs runs jobs.\npackage jobs\n", 1))
	if _, err := c.call(toolloop.WriteToolName, map[string]any{"path": "jobs.go", "content": jobFile + "\nfunc Stop() {}\n"}); err != nil {
		t.Fatal(err)
	}
	if got := c.file(); !strings.HasPrefix(got, "// Package jobs runs jobs.\n") || !strings.HasSuffix(got, "func Stop() {}\n") {
		t.Fatalf("file:\n%s", got)
	}
	c.behind("jobs.go", strings.Replace(c.file(), "errNil", "ErrNil", 1))
	_, err := c.call(toolloop.WriteToolName, map[string]any{"path": "jobs.go", "content": strings.Replace(jobFile, "errNil", "errMissing", 1)})
	if err == nil || !strings.Contains(err.Error(), "+\t\treturn ErrNil") {
		t.Fatalf("a clash was written over: %v", err)
	}
}

func TestWithoutALedgerNothingIsDifferent(t *testing.T) {
	c := converse(t)
	c.ctx = t.Context()
	c.behind("jobs.go", strings.Replace(jobFile, "errNil", "ErrNil", 1))
	if _, err := c.call(toolloop.EditFileToolName, map[string]any{"path": "jobs.go", "old": "return errNil", "new": "x"}); err == nil {
		t.Fatal("an edit was made up")
	}
	if _, err := c.call(toolloop.WriteToolName, map[string]any{"path": "jobs.go", "content": "package x\n"}); err != nil || c.file() != "package x\n" {
		t.Fatalf("%v\n%s", err, c.file())
	}
}
