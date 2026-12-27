package toolloop_test

import (
	"context"
	"encoding/json"
	"errors"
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

func (c *conversation) edits(edits ...map[string]any) (string, error) {
	c.t.Helper()
	return c.call(toolloop.EditFileToolName, map[string]any{"edits": edits})
}

func (c *conversation) expect(name, want string) {
	c.t.Helper()
	data, err := os.ReadFile(filepath.Join(c.root, name))
	if err != nil {
		c.t.Fatal(err)
	}
	if string(data) != want {
		c.t.Errorf("%s = %q, want %q", name, data, want)
	}
}

func TestAListOfEditsReconcilesEachFileAndReturnsOneDiff(t *testing.T) {
	c := converse(t)
	c.behind("jobs.go", strings.Replace(jobFile, "errNil", "ErrNil", 1))
	c.behind("main.go", "package main\n\nvar a = 1\nvar b = 2\n")
	out, err := c.edits(
		map[string]any{"path": "jobs.go", "old": "\t\treturn errNil\n\t}\n\treturn s.start()", "new": "\t\treturn errNil\n\t}\n\tlog(s)\n\treturn s.start()"},
		map[string]any{"path": "main.go", "old": "var a = 1", "new": "var a = 3"},
		map[string]any{"path": "main.go", "old": "var a = 3\nvar b = 2", "new": "var a = 3\nvar b = 4"},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--- jobs.go", "merged", "--- main.go", "-var a = 1", "+var b = 4", "wrote 2 file(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the result lacks %q:\n%s", want, out)
		}
	}
	c.expect("jobs.go", strings.Replace(jobFile, "errNil\n\t}\n", "ErrNil\n\t}\n\tlog(s)\n", 1))
	c.expect("main.go", "package main\n\nvar a = 3\nvar b = 4\n")
}

func TestAListOfEditsWritesNothingWhenOneDoesNotFit(t *testing.T) {
	c := converse(t)
	c.behind("main.go", "package main\n")
	fits := map[string]any{"path": "main.go", "old": "main", "new": "tool"}
	for name, misfit := range map[string]map[string]any{
		"text that is not there": {"path": "jobs.go", "old": "nowhere", "new": "x"},
		"an ambiguous text":      {"path": "jobs.go", "old": "return", "new": "x"},
		"a file outside":         {"path": "../outside.go", "old": "a", "new": "b"},
		"a missing file":         {"path": "missing.go", "old": "a", "new": "b"},
		"no path":                {"old": "a", "new": "b"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := c.edits(fits, misfit)
			if err == nil || !strings.Contains(err.Error(), "no file was written, as edits[1] failed") {
				t.Errorf("err = %v, want it to name edits[1] and say that no file was written", err)
			}
			c.expect("main.go", "package main\n")
			c.expect("jobs.go", jobFile)
		})
	}
}

func TestAClashOnAnEarlierEditOfTheCallIsNotTakenForWhatTheModelSaw(t *testing.T) {
	c := converse(t)
	if _, err := c.edits(
		map[string]any{"path": "jobs.go", "old": "return errNil", "new": "return errStaged"},
		map[string]any{"path": "jobs.go", "old": "return errNil", "new": "return errOther"},
	); err == nil {
		t.Fatal("two edits of the same words were both accepted")
	}
	c.behind("jobs.go", strings.Replace(jobFile, "errNil", "errUser", 1))
	if _, err := c.call(toolloop.EditFileToolName, map[string]any{"path": "jobs.go", "old": "return errStaged", "new": "return errMissing"}); err == nil || strings.Contains(err.Error(), "changed since you saw it") {
		t.Fatalf("err = %v, want text that was never in the file to be unknown", err)
	}
}

func TestAFailedWriteOfAListOfEditsSaysWhatWasRestored(t *testing.T) {
	c := converse(t)
	tooLongToStage := strings.Repeat("n", 250)
	c.behind(tooLongToStage, "old\n")
	_, err := c.edits(
		map[string]any{"path": "jobs.go", "old": "errNil", "new": "errMissing"},
		map[string]any{"path": tooLongToStage, "old": "old", "new": "new"},
	)
	if err == nil || !strings.Contains(err.Error(), "- jobs.go: restored") {
		t.Errorf("err = %v, want it to say that jobs.go was restored", err)
	}
	c.expect("jobs.go", jobFile)
	c.expect(tooLongToStage, "old\n")
}

func TestAListOfEditsBesideASingleEditIsRefused(t *testing.T) {
	c := converse(t)
	_, err := c.call(toolloop.EditFileToolName, map[string]any{"path": "jobs.go", "old": "errNil", "new": "x", "edits": []any{map[string]any{"path": "jobs.go", "old": "return s.start()", "new": "return nil"}}})
	if err == nil {
		t.Error("both forms in one call were accepted, want a refusal")
	}
	c.expect("jobs.go", jobFile)
}

func TestAnEditWithoutANewStringIsRefusedBeforeAnyWrite(t *testing.T) {
	c := converse(t)
	c.behind("main.go", "package main\n")
	fits := map[string]any{"path": "main.go", "old": "main", "new": "tool"}
	for name, incomplete := range map[string]map[string]any{
		"missing": {"path": "jobs.go", "old": "return errNil"},
		"null":    {"path": "jobs.go", "old": "return errNil", "new": nil},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := c.call(toolloop.EditFileToolName, incomplete); err == nil || !strings.Contains(err.Error(), "the new string is missing") {
				t.Errorf("single edit err = %v, want a refusal, as a %s new must not delete", err, name)
			}
			if _, err := c.edits(fits, incomplete); err == nil || !strings.Contains(err.Error(), "edits[1] failed: the new string is missing") {
				t.Errorf("list err = %v, want edits[1] refused", err)
			}
			c.expect("main.go", "package main\n")
			c.expect("jobs.go", jobFile)
		})
	}
}

func TestAnEmptyNewStringDeletesTheOldOne(t *testing.T) {
	c := converse(t)
	c.behind("main.go", "package main\n\nvar a = 1\n")
	if _, err := c.call(toolloop.EditFileToolName, map[string]any{"path": "main.go", "old": "\nvar a = 1\n", "new": ""}); err != nil {
		t.Fatal(err)
	}
	c.expect("main.go", "package main\n")
}

func TestAFailureOnStagedTextDoesNotPassItOffAsTheFile(t *testing.T) {
	staging := map[string]any{"path": "jobs.go", "old": "return errNil", "new": "return errStaged"}
	t.Run("a clash", func(t *testing.T) {
		c := converse(t)
		c.behind("jobs.go", jobFile)
		if _, err := c.call(toolloop.ReadFileToolName, map[string]any{"path": "jobs.go"}); err != nil {
			t.Fatal(err)
		}
		_, err := c.edits(staging, map[string]any{"path": "jobs.go", "old": "return errNil", "new": "return errOther"})
		if !errors.Is(err, edit.ErrClash) || !strings.Contains(err.Error(), "no file was written, as edits[1] failed") || strings.Contains(err.Error(), "errStaged") {
			t.Errorf("err = %v, want a clash at edits[1] that does not quote the staged text", err)
		}
	})
	t.Run("a near miss", func(t *testing.T) {
		c := converse(t)
		c.behind("jobs.go", jobFile)
		_, err := c.edits(staging, map[string]any{"path": "jobs.go", "old": "return errStaged\nnowhere", "new": "x"})
		if err == nil || !strings.Contains(err.Error(), "not what the file holds") {
			t.Errorf("err = %v, want the quoted line marked as staged", err)
		}
	})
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
