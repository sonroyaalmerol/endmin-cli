package codegraph_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp/fake"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
)

func TestMain(m *testing.M) {
	fake.Main()
	os.Exit(m.Run())
}

const (
	useSource = "package retry\r\n\r\nfunc use() { backoffs := 1; backoff(backoffs) }\r\n"
	rename    = `{"symbol":"backoff","newName":"wait","mode":"preview"}`
	apply     = `{"symbol":"backoff","newName":"wait","mode":"apply"}`
)

type renameRepo struct {
	root, decl, use string
	served          fake.Script
}

func newRenameRepo(t *testing.T) renameRepo {
	t.Helper()
	root, err := filepath.EvalSymlinks(newCodeRepo(t, "retry.go", retrySource))
	if err != nil {
		t.Fatal(err)
	}
	repo := renameRepo{root: root, decl: filepath.Join(root, "retry.go"), use: filepath.Join(root, "use.go")}
	if err := os.WriteFile(repo.use, []byte(useSource), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.served = fake.Script{Log: filepath.Join(t.TempDir(), "log")}
	repo.renames(t, repo.decl, repo.use)
	return repo
}

func (r *renameRepo) renames(t *testing.T, decl, use string) {
	t.Helper()
	body := `{"changes":{
		"` + lsp.URI(decl) + `":[{"range":{"start":{"line":4,"character":5},"end":{"line":4,"character":12}},"newText":"wait"}],
		"` + lsp.URI(use) + `":[{"range":{"start":{"line":2,"character":28},"end":{"line":2,"character":35}},"newText":"wait"}]}}`
	r.served.Replies = map[string]json.RawMessage{"textDocument/rename": json.RawMessage(body)}
}

func semantic(t *testing.T, launch lsp.Launcher) codegraph.Semantic {
	t.Helper()
	made := codegraph.NewSemantic(lsp.Config{Launch: launch})
	t.Cleanup(func() {
		if err := made.Close(); err != nil {
			t.Errorf("Close = %v, want the server stopped cleanly", err)
		}
	})
	return made
}

func missingServer(context.Context, lsp.Command) (io.ReadWriteCloser, error) {
	return nil, errors.New("gopls is not installed")
}

func semanticRun(t *testing.T, ctx context.Context, tools codegraph.Semantic, root, name, args string) (string, error) {
	t.Helper()
	return loopTool(t, tools.LoopTools(root), name).Run(ctx, json.RawMessage(args))
}

func contents(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReferencesAskAboutTheWholeIdentifierAndShowWorkspacePositions(t *testing.T) {
	repo := newRenameRepo(t)
	repo.served.Replies = map[string]json.RawMessage{"textDocument/references": json.RawMessage(`[{"uri":"` + lsp.URI(repo.decl) + `","range":{"start":{"line":2,"character":32},"end":{"line":2,"character":39}}}]`)}
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	got, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeReferencesTool, `{"symbol":"backoff","path":"use.go","line":3}`)
	if want := "retry.go:3:33\n[1 of 1 locations shown]"; err != nil || got != want {
		t.Fatalf("code_references = %q (%v), want %q", got, err, want)
	}
	received, err := repo.served.Received()
	if err != nil || !strings.Contains(strings.Join(received, "\n"), `"position":{"line":2,"character":28}`) {
		t.Fatalf("server received %v (%v), want the call of backoff, not the variable backoffs", received, err)
	}
}

func TestSemanticLookupsRefuseAPlaceTheyCannotFind(t *testing.T) {
	repo := newRenameRepo(t)
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	for args, want := range map[string]error{
		`{"symbol":"backoff","path":"use.go"}`:          codegraph.ErrSemanticLine,
		`{"symbol":"backoff","path":"use.go","line":1}`: codegraph.ErrSemanticSymbol,
	} {
		if _, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeReferencesTool, args); !errors.Is(err, want) {
			t.Fatalf("code_references %s = %v, want %q", args, err, want)
		}
	}
}

func TestReferencesComeFromTheStaticGraphWithoutAServer(t *testing.T) {
	repo := newRenameRepo(t)
	got, err := semanticRun(t, t.Context(), semantic(t, missingServer), repo.root, codegraph.CodeReferencesTool, `{"symbol":"backoff"}`)
	if err != nil || !strings.Contains(got, "static code graph") || !strings.Contains(got, ".Retry") {
		t.Fatalf("code_references = %q (%v), want the static callers marked as such", got, err)
	}
}

func TestDiagnosticsWithoutAServerDoNotReportAFileAsClean(t *testing.T) {
	repo := newRenameRepo(t)
	got, err := semanticRun(t, t.Context(), semantic(t, missingServer), repo.root, codegraph.CodeDiagnosticsTool, `{"paths":["use.go"]}`)
	if err != nil || got == codegraph.NoDiagnostics || !strings.Contains(got, "gopls is not installed") {
		t.Fatalf("code_diagnostics = %q (%v), want that nothing is known", got, err)
	}
}

func TestDiagnosticsReadOnlyTheWorkspaceAndTheAddedDirectories(t *testing.T) {
	repo := newRenameRepo(t)
	outside := filepath.Join(newCodeRepo(t, "other.go", otherSource), "other.go")
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	args := `{"paths":["` + filepath.ToSlash(outside) + `"]}`
	if _, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeDiagnosticsTool, args); !errors.Is(err, codegraph.ErrSemanticOutside) {
		t.Fatalf("code_diagnostics outside the workspace = %v, want a refusal", err)
	}
	tools.AddDirs = []string{filepath.Dir(outside)}
	got, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeDiagnosticsTool, args)
	if err != nil || got != codegraph.NoDiagnostics {
		t.Fatalf("code_diagnostics in an added directory = %q (%v), want %q", got, err, codegraph.NoDiagnostics)
	}
}

func TestARenameIsPreviewedThenWrittenToEveryFileAfterASnapshot(t *testing.T) {
	repo := newRenameRepo(t)
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	tools.Writes = true
	var atSnapshot []string
	tools.Watch = func(context.Context, string, json.RawMessage) func() {
		atSnapshot = append(atSnapshot, contents(t, repo.use))
		return func() { atSnapshot = append(atSnapshot, contents(t, repo.use)) }
	}
	ledger := edit.New()
	ctx := edit.With(t.Context(), ledger)
	wantUse := strings.Replace(useSource, "backoff(", "wait(", 1)

	preview, err := semanticRun(t, ctx, tools, repo.root, codegraph.CodeRenameTool, rename)
	if err != nil || !strings.Contains(preview, "+func wait(n int) int {") || contents(t, repo.use) != useSource {
		t.Fatalf("preview = %q (%v), want a diff and untouched files", preview, err)
	}
	got, err := semanticRun(t, ctx, tools, repo.root, codegraph.CodeRenameTool, apply)
	if err != nil || !strings.Contains(got, "use.go") {
		t.Fatalf("apply = %q (%v), want both files named", got, err)
	}
	if contents(t, repo.use) != wantUse || !strings.Contains(contents(t, repo.decl), "func wait(") {
		t.Fatalf("files = %q and %q, want both renamed with their line endings", contents(t, repo.use), contents(t, repo.decl))
	}
	if len(atSnapshot) != 2 || atSnapshot[0] != useSource || atSnapshot[1] != wantUse {
		t.Fatalf("watched contents = %q, want the snapshot taken before the write and closed after", atSnapshot)
	}
	if !ledger.Knows(repo.use) {
		t.Fatal("the ledger does not know the renamed file, so a later edit cannot merge with it")
	}
}

func TestARenameIsNotWrittenWhereFilesMayNotChange(t *testing.T) {
	repo := newRenameRepo(t)
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	if _, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeRenameTool, rename); err != nil {
		t.Fatal(err)
	}
	_, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeRenameTool, apply)
	if !errors.Is(err, codegraph.ErrRenameReadOnly) || contents(t, repo.use) != useSource {
		t.Fatalf("read-only apply = %v, want %q and untouched files", err, codegraph.ErrRenameReadOnly)
	}
}

func TestARenameNeedsItsPreview(t *testing.T) {
	repo := newRenameRepo(t)
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	tools.Writes = true
	_, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeRenameTool, apply)
	if !errors.Is(err, codegraph.ErrRenameUnprepared) || contents(t, repo.use) != useSource {
		t.Fatalf("apply without preview = %v, want %q", err, codegraph.ErrRenameUnprepared)
	}
}

func TestARenameWritesNothingAfterAPreviewedFileChanged(t *testing.T) {
	repo := newRenameRepo(t)
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	tools.Writes = true
	if _, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeRenameTool, rename); err != nil {
		t.Fatal(err)
	}
	changed := useSource + "// more\r\n"
	if err := os.WriteFile(repo.use, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeRenameTool, apply)
	if !errors.Is(err, codegraph.ErrRenameStale) {
		t.Fatalf("apply after a change = %v, want %q", err, codegraph.ErrRenameStale)
	}
	if contents(t, repo.decl) != retrySource || contents(t, repo.use) != changed {
		t.Fatalf("files = %q and %q, want neither written", contents(t, repo.decl), contents(t, repo.use))
	}
}

func TestARenameReachingOutsideTheWorkspaceIsRefused(t *testing.T) {
	repo := newRenameRepo(t)
	outside := filepath.Join(newCodeRepo(t, "use.go", useSource), "use.go")
	repo.renames(t, repo.decl, outside)
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	if _, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeRenameTool, rename); !errors.Is(err, codegraph.ErrSemanticOutside) {
		t.Fatalf("preview = %v, want a refusal of the outside file", err)
	}
}

func TestARenameWithoutAServerListsTheCallersToEdit(t *testing.T) {
	repo := newRenameRepo(t)
	_, err := semanticRun(t, t.Context(), semantic(t, missingServer), repo.root, codegraph.CodeRenameTool, rename)
	byHand, ok := errors.AsType[*codegraph.ByHandError](err)
	if !ok || !errors.Is(err, lsp.ErrUnavailable) || !strings.Contains(byHand.Callers, ".Retry") {
		t.Fatalf("preview without a server = %v, want ErrUnavailable and the static callers", err)
	}
}

func TestARenameWritesNothingAfterACallerAppears(t *testing.T) {
	repo := newRenameRepo(t)
	tools := semantic(t, repo.served.Launcher(lsp.Process))
	tools.Writes = true
	if _, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeRenameTool, rename); err != nil {
		t.Fatal(err)
	}
	changed := "package retry\nfunc Added()int{return backoff(3)}\n"
	if err := os.WriteFile(filepath.Join(repo.root, "extra.go"), []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := semanticRun(t, t.Context(), tools, repo.root, codegraph.CodeRenameTool, apply)
	if !errors.Is(err, codegraph.ErrRenameStale) {
		t.Fatalf("apply after a change = %v, want %q", err, codegraph.ErrRenameStale)
	}
	if contents(t, repo.decl) != retrySource || contents(t, repo.use) != useSource {
		t.Fatalf("files = %q and %q, want neither written", contents(t, repo.decl), contents(t, repo.use))
	}
}
