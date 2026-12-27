package implement

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
)

func observeRun(g *ProjectChecked, id, command, result string, failed bool) {
	args := programArgs(strings.Fields(command)...)
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: id, Name: toolloop.RunProgramToolName, Text: args})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: id, Name: toolloop.RunProgramToolName, Text: result, Failed: failed})
}

func programArgs(argv ...string) string {
	args, err := json.Marshal(map[string]any{"argv": argv})
	if err != nil {
		panic(err)
	}
	return string(args)
}

func observeGoEdit(g *ProjectChecked, id string) {
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: id, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
}

func startProjectCheck(g *ProjectChecked, id string) {
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: id, Name: toolloop.ProjectCheckToolName, Text: `{"kind":"build"}`})
}

func finishProjectCheck(g *ProjectChecked, id string, check projectcheck.Result) {
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: id, Name: toolloop.ProjectCheckToolName, Text: passingReport, Check: &check})
}

func resultWith(g *ProjectChecked, status projectcheck.Status) projectcheck.Result {
	return projectcheck.Result{Kind: projectcheck.KindTest, Status: status, Complete: true, Root: g.root}
}

func passingResult(g *ProjectChecked) projectcheck.Result {
	return resultWith(g, projectcheck.StatusPassed)
}

func failingResult(g *ProjectChecked) projectcheck.Result {
	return resultWith(g, projectcheck.StatusFailed)
}

func emptyResult(g *ProjectChecked) projectcheck.Result {
	return resultWith(g, projectcheck.StatusEmpty)
}

func passProjectCheck(g *ProjectChecked, id string) {
	startProjectCheck(g, id)
	finishProjectCheck(g, id, passingResult(g))
}

func TestAnUncheckedEditIsSentBackOnEverySubmission(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	for submission := range 3 {
		if g.problem() == nil {
			t.Fatalf("submission %d of an unchecked edit was accepted, want every one sent back until a check passes", submission+1)
		}
	}
}

func TestAPassingProjectCheckClearsAnEdit(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	passProjectCheck(g, "p1")
	if err := g.problem(); err != nil {
		t.Fatalf("problem after a passing check of the edit = %v, want nil", err)
	}
}

func TestAFailingProjectCheckDoesNotClearAnEdit(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	startProjectCheck(g, "p1")
	finishProjectCheck(g, "p1", failingResult(g))
	if g.problem() == nil {
		t.Fatal("a failing check cleared the edit, want only a passing one to count")
	}
}

func observeRename(g *ProjectChecked, mode string) {
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "r1", Name: codegraphtools.CodeRenameTool, Text: `{"symbol":"a","newName":"b","mode":"` + mode + `"}`})
}

func TestAnAppliedRenameNeedsACheck(t *testing.T) {
	g := &ProjectChecked{}
	observeRename(g, codegraphtools.RenameApply)
	if g.problem() == nil {
		t.Fatal("an applied rename was accepted unchecked, want it to count as an edit")
	}
}

func TestAPreviewedRenameNeedsNoCheck(t *testing.T) {
	g := &ProjectChecked{}
	observeRename(g, codegraphtools.RenamePreview)
	if err := g.problem(); err != nil {
		t.Fatalf("problem after a preview = %v, want nil as nothing was written", err)
	}
}

const (
	embeddedPage = "page.html"
	moduleFile   = "go.mod"
	moduleText   = "module example.com/site\n"
)

func goWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testkit.GitInitEmpty(t, dir)
	writeWorkspaceFile(t, dir, moduleFile, moduleText)
	writeWorkspaceFile(t, dir, embeddedPage, "committed")
	testkit.GitCommitAll(t, dir, "init")
	return dir
}

func writeWorkspaceFile(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func renameWorkspaceFile(t *testing.T, dir, from, to string) {
	t.Helper()
	if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
		t.Fatal(err)
	}
}

func observeSuccessfulRun(g *ProjectChecked, command string) {
	observeRun(g, "command", command, "exit code: 0", false)
}

func TestACommandRenameAfterAPassingCheckNeedsANewCheck(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	observeGoEdit(g, "e1")
	passProjectCheck(g, "p1")
	renameWorkspaceFile(t, dir, embeddedPage, "renamed.html")
	observeSuccessfulRun(g, "mv page.html renamed.html")
	if g.problem() == nil {
		t.Fatal("a rename by a command after the passing check was accepted, want a new check")
	}
	passProjectCheck(g, "p2")
	if err := g.problem(); err != nil {
		t.Fatalf("problem after a passing check of the renamed file = %v, want nil", err)
	}
}

func TestACommandChangeWithoutAnyEditNeedsACheck(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	writeWorkspaceFile(t, dir, "generated.go", "package site\n")
	observeSuccessfulRun(g, "go generate ./...")
	if g.problem() == nil {
		t.Fatal("a file generated by a command was accepted unchecked, want a check though no edit tool ran")
	}
}

func TestACommandChangeDuringACheckNeedsANewCheck(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	startProjectCheck(g, "p1")
	writeWorkspaceFile(t, dir, embeddedPage, "changed during the check")
	observeSuccessfulRun(g, "cp other.html page.html")
	finishProjectCheck(g, "p1", passingResult(g))
	if g.problem() == nil {
		t.Fatal("a file changed while the check ran was accepted, want the state at the start of the check to count")
	}
}

func TestABackgroundChangeAfterAPassingCheckNeedsANewCheck(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "w1", Name: toolloop.BackgroundToolName, Text: `{"action":"start","argv":["watcher"]}`})
	passProjectCheck(g, "p1")
	writeWorkspaceFile(t, dir, embeddedPage, "written by the watcher")
	if g.problem() == nil {
		t.Fatal("a file changed by a background process after the passing check was accepted, want a new check")
	}
}

const (
	checkReport   = "report.xml"
	passingReport = "go test ./...: pass"
	backgroundJob = `{"action":"start","argv":["watcher"]}`
)

func reportingCheck(t *testing.T, g *ProjectChecked, dir, id string, check projectcheck.Result) {
	t.Helper()
	startProjectCheck(g, id)
	writeWorkspaceFile(t, dir, checkReport, "written by "+id)
	finishProjectCheck(g, id, check)
}

func TestACheckThatWritesADifferentReportEachRunStaysPassed(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	for _, id := range []string{"p1", "p2"} {
		observeGoEdit(g, "edit before "+id)
		reportingCheck(t, g, dir, id, passingResult(g))
		observeSuccessfulRun(g, "git status")
		if err := g.problem(); err != nil {
			t.Fatalf("problem after passing check %s that wrote its report = %v, want its own output accepted", id, err)
		}
	}
}

func TestAReportWrittenByAFailingCheckIsNotAnUncheckedChange(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	reportingCheck(t, g, dir, "p1", failingResult(g))
	observeSuccessfulRun(g, "git status")
	if err := g.problem(); err != nil {
		t.Fatalf("problem after a failing check wrote its report and nothing else changed = %v, want nil", err)
	}
}

func TestAFailingCheckDoesNotClearAnEarlierCommandChange(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	writeWorkspaceFile(t, dir, "generated.go", "package site\n")
	observeSuccessfulRun(g, "go generate ./...")
	reportingCheck(t, g, dir, "p1", failingResult(g))
	if g.problem() == nil {
		t.Fatal("a failing check cleared a file generated before it, want only a passing one to count")
	}
}

func problemAfterRunChangesAFile(t *testing.T, command string) error {
	t.Helper()
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "c", Name: toolloop.RunProgramToolName, Text: programArgs(strings.Fields(command)...)})
	writeWorkspaceFile(t, dir, embeddedPage, "changed by the run")
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "c", Name: toolloop.RunProgramToolName, Text: "exit code: 0"})
	return g.problem()
}

func TestACheckRunWithARewriteFlagNeedsACheckOfItsRewrite(t *testing.T) {
	for _, command := range []string{
		"golangci-lint run --fix",
		"golangci-lint run --fix=true",
		"go test ./... -update",
		"go test ./... -update=true",
		"ruff check --fix-only",
		"ruff check --fix-only=true",
		"ruff check --add-noqa",
		"ruff check --add-noqa=legacy",
		"ruff check --add-noqa=false",
		"golangci-lint run --fix=false --fix",
	} {
		if problemAfterRunChangesAFile(t, command) == nil {
			t.Errorf("a file rewritten by %q was accepted as check output, want a check of the rewrite", command)
		}
	}
}

func TestACheckRunWithADisabledRewriteFlagStillCounts(t *testing.T) {
	for _, command := range []string{
		"golangci-lint run --fix=false",
		"go test ./... -update=false",
		"ruff check --fix-only=false",
	} {
		if err := problemAfterRunChangesAFile(t, command); err != nil {
			t.Errorf("problem after a passing %q = %v, want its output accepted since it rewrites nothing", command, err)
		}
	}
}

func TestAFileChangedDuringACheckWhileABackgroundJobRunsNeedsANewCheck(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "w1", Name: toolloop.BackgroundToolName, Text: backgroundJob})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "w1", Name: toolloop.BackgroundToolName, Text: "job bg1: running"})
	reportingCheck(t, g, dir, "p1", passingResult(g))
	if g.problem() == nil {
		t.Fatal("a file changed while a background job ran beside the check was accepted, want a new check since the job may have written it")
	}
}

func TestACheckAfterItsBackgroundJobStoppedMayWriteItsReport(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	for _, event := range []struct{ id, args string }{{"w1", backgroundJob}, {"w2", `{"action":"stop","id":"bg1"}`}} {
		g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: event.id, Name: toolloop.BackgroundToolName, Text: event.args})
		g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: event.id, Name: toolloop.BackgroundToolName, Text: "job bg1"})
	}
	reportingCheck(t, g, dir, "p1", passingResult(g))
	if err := g.problem(); err != nil {
		t.Fatalf("problem after a passing check with no background job left = %v, want its report accepted", err)
	}
}

func TestACommandThatChangesNothingKeepsThePassingCheck(t *testing.T) {
	dir := goWorkspace(t)
	writeWorkspaceFile(t, dir, "earlier.txt", "uncommitted before the pass")
	g := NewProjectChecked(t.Context(), dir)
	writeWorkspaceFile(t, dir, "a.go", "package site\n")
	observeGoEdit(g, "e1")
	passProjectCheck(g, "p1")
	observeSuccessfulRun(g, "git status")
	if err := g.problem(); err != nil {
		t.Fatalf("problem after a command that changed nothing = %v, want the passing check to stand", err)
	}
}

func TestACommandChangeToAnUncommittedFileIsSeenFromASubdirectory(t *testing.T) {
	module := filepath.Join(goWorkspace(t), "module")
	if err := os.Mkdir(module, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceFile(t, module, moduleFile, moduleText)
	g := NewProjectChecked(t.Context(), module)
	passProjectCheck(g, "p1")
	writeWorkspaceFile(t, module, moduleFile, "module example.com/changed\n")
	observeSuccessfulRun(g, "go mod edit -module example.com/changed")
	if g.problem() == nil {
		t.Fatal("a second change of an uncommitted file below the repository root was accepted, want a new check")
	}
}

func TestACommandChangeBeforeTheFirstCommitNeedsACheck(t *testing.T) {
	dir := t.TempDir()
	testkit.GitInitEmpty(t, dir)
	writeWorkspaceFile(t, dir, moduleFile, moduleText)
	g := NewProjectChecked(t.Context(), dir)
	writeWorkspaceFile(t, dir, "generated.go", "package site\n")
	observeSuccessfulRun(g, "go generate ./...")
	if g.problem() == nil {
		t.Fatal("a generated file in a repository without commits was accepted unchecked, want a check")
	}
}

func TestCommandsOutsideARepositoryKeepThePassingCheck(t *testing.T) {
	dir := t.TempDir()
	writeWorkspaceFile(t, dir, moduleFile, moduleText)
	g := NewProjectChecked(t.Context(), dir)
	observeGoEdit(g, "e1")
	passProjectCheck(g, "p1")
	observeSuccessfulRun(g, "ls")
	if err := g.problem(); err != nil {
		t.Fatalf("problem outside a repository after a passing check = %v, want nil", err)
	}
}

func TestAWorkspaceThatCanNoLongerBeComparedIsSentBack(t *testing.T) {
	dir := goWorkspace(t)
	g := NewProjectChecked(t.Context(), dir)
	observeSuccessfulRun(g, "ls")
	renameWorkspaceFile(t, dir, ".git", "moved-git")
	passProjectCheck(g, "p1")
	if g.problem() == nil {
		t.Fatal("a workspace whose repository became unreadable was accepted, want it sent back since command changes are unknown")
	}
}

func TestAWorkspaceWithoutChecksIsNeverSentBack(t *testing.T) {
	g := NewProjectChecked(t.Context(), testkit.GitRepo(t))
	observeGoEdit(g, "e1")
	if err := g.problem(); err != nil {
		t.Fatalf("problem in a workspace with no supported check = %v, want nil", err)
	}
}

func TestProjectGateTracksSourcePathsAndInlineWrites(t *testing.T) {
	for _, path := range []string{"calc.py", "src/main.rs", "lib/math.ts"} {
		g := &ProjectChecked{}
		g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.WriteToolName, Text: `{"path":"` + path + `"}`})
		if g.problem() == nil {
			t.Fatalf("%s was not checked", path)
		}
	}
	g := &ProjectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.RunScriptToolName, Text: `{"write":true}`})
	startProjectCheck(g, "p1")
	finishProjectCheck(g, "p1", emptyResult(g))
	if g.problem() == nil {
		t.Fatal("an empty test selection cleared the gate")
	}
}

func TestPassingNativeCheckProgramsClearTheGate(t *testing.T) {
	for _, command := range []string{"go test ./...", "go vet ./...", "go test -run TestFoo ./...", "pytest -q", "python3 -m pytest", "ruff check .", "uv run ruff check .", "mypy src", "tsc --noEmit", "npm test", "npm run typecheck"} {
		g := &ProjectChecked{}
		observeGoEdit(g, "e1")
		observeRun(g, "b1", command, "ok\nexit code: 0", false)
		if g.problem() != nil {
			t.Fatalf("%q did not count as a passing check", command)
		}
	}
}

func TestAGoTestThatRunsATestInOnePackageClearsTheGate(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	observeRun(g, "b1", "go test -run TestX ./...", "ok  \tpkg/a\t0.1s [no tests to run]\nok  \tpkg/c\t0.2s\nexit code: 0", false)
	if g.pending {
		t.Fatal("a run_program go test that ran a test in one package did not clear the gate")
	}
}

func TestEditAfterAPassingProgramCheckReArmsTheGate(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	observeRun(g, "b1", "go test ./...", "ok\nexit code: 0", false)
	if g.pending {
		t.Fatal("the passing program check did not clear the gate")
	}
	observeGoEdit(g, "e2")
	if g.problem() == nil {
		t.Fatal("an edit after a passing program check was not sent back")
	}
}

func TestACheckStartedBeforeAnEditCannotClearTheGate(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "b1", Name: toolloop.RunProgramToolName, Text: programArgs("go", "test", "./...")})
	observeGoEdit(g, "e2")
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "b1", Name: toolloop.RunProgramToolName, Text: "ok\nexit code: 0"})
	if g.problem() == nil {
		t.Fatal("a program check started before an edit cleared the gate")
	}
}

func TestAProjectCheckStartedBeforeAnEditCannotClearTheGate(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	startProjectCheck(g, "p1")
	observeGoEdit(g, "e2")
	finishProjectCheck(g, "p1", passingResult(g))
	if g.problem() == nil {
		t.Fatal("a project check started before an edit cleared the gate, want only a check of the current files to count")
	}
}

func TestAFreshProjectCheckClearsTheGateWhileAStaleOneIsStillRunning(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	startProjectCheck(g, "p1")
	observeGoEdit(g, "e2")
	startProjectCheck(g, "p2")
	finishProjectCheck(g, "p2", passingResult(g))
	if err := g.problem(); err != nil {
		t.Fatalf("problem after a passing check of the current files = %v, want nil", err)
	}
}

func TestAProjectCheckResultWithoutItsStartCannotClearTheGate(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	finishProjectCheck(g, "p1", passingResult(g))
	if g.problem() == nil {
		t.Fatal("a project check with no recorded start cleared the gate, want its edit generation known first")
	}
}

func gateAfterCheckOfAnEdit(change func(*projectcheck.Result)) error {
	g := &ProjectChecked{root: "/work"}
	observeGoEdit(g, "e1")
	startProjectCheck(g, "p1")
	check := passingResult(g)
	change(&check)
	finishProjectCheck(g, "p1", check)
	return g.problem()
}

func TestFailedTestsOfEarlierRunsAndChecksAreRememberedOnce(t *testing.T) {
	earlier := projectcheck.TestID{Package: "m/a", Name: "TestEarlier"}
	later := projectcheck.TestID{Package: "m/a", Name: "TestLater"}
	g := &ProjectChecked{}
	g.AddFailedTests([]projectcheck.TestID{earlier})
	check := failingResult(g)
	check.FailedTests = []projectcheck.TestID{earlier, later}
	startProjectCheck(g, "p1")
	finishProjectCheck(g, "p1", check)
	if got := g.failedTests(); !slices.Equal(got, []projectcheck.TestID{earlier, later}) {
		t.Errorf("failed tests = %v, want the earlier and the new failure once each for previously_failed", got)
	}
}

func TestAReportThatSaysPassWithoutAResultDoesNotClearTheGate(t *testing.T) {
	g := &ProjectChecked{}
	observeGoEdit(g, "e1")
	startProjectCheck(g, "p1")
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "p1", Name: toolloop.ProjectCheckToolName, Text: passingReport})
	if g.problem() == nil {
		t.Fatal("report text ending in pass cleared the gate, want a structured result required")
	}
}

func TestAResultOfAnotherWorkspaceDoesNotClearTheGate(t *testing.T) {
	if gateAfterCheckOfAnEdit(func(r *projectcheck.Result) { r.Root = "/elsewhere" }) == nil {
		t.Fatal("a check of another workspace cleared the gate, want only this workspace to count")
	}
}

func TestAnIncompleteResultDoesNotClearTheGate(t *testing.T) {
	if gateAfterCheckOfAnEdit(func(r *projectcheck.Result) { r.Complete = false }) == nil {
		t.Fatal("a truncated check cleared the gate, want the whole run required")
	}
}

func TestAnEmptySelectionDoesNotClearTheGate(t *testing.T) {
	if gateAfterCheckOfAnEdit(func(r *projectcheck.Result) { r.Status = projectcheck.StatusEmpty }) == nil {
		t.Fatal("a run of no tests cleared the gate, want a test that ran")
	}
}

func TestAFormatCheckDoesNotClearTheGate(t *testing.T) {
	if gateAfterCheckOfAnEdit(func(r *projectcheck.Result) { r.Kind = projectcheck.KindFmt }) == nil {
		t.Fatal("a format check cleared the gate, want a build, lint or test")
	}
}

func TestEditingAnAssetAfterAPassingProjectCheckReArmsTheGate(t *testing.T) {
	for _, path := range []string{"web/page.html", "migrations/001.sql", "testdata/golden.txt", moduleFile, "prompts/system.md", "docs/guide.rst"} {
		g := &ProjectChecked{}
		observeGoEdit(g, "e1")
		startProjectCheck(g, "p1")
		finishProjectCheck(g, "p1", passingResult(g))
		g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "e2", Name: toolloop.EditFileToolName, Text: `{"path":"` + path + `"}`})
		if g.problem() == nil {
			t.Errorf("an edit of %s after a passing check was not sent back, want a new check since the build may read it", path)
		}
	}
}

func shellScriptCall(t *testing.T, command string) llm.ToolCall {
	t.Helper()
	return llm.ToolCall{Name: toolloop.RunProgramToolName, Arguments: programArgs("sh", "-c", command)}
}

type programInput struct {
	Action  string            `json:"action,omitempty"`
	Command string            `json:"command,omitempty"`
	Argv    []string          `json:"argv,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

func toolCall(t *testing.T, tool string, args programInput) llm.ToolCall {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return llm.ToolCall{Name: tool, Arguments: string(encoded)}
}

func argvCall(t *testing.T, argv ...string) llm.ToolCall {
	t.Helper()
	return toolCall(t, toolloop.RunProgramToolName, programInput{Argv: argv})
}

func linkedWorktree(t *testing.T) (main, admin, worktree string) {
	t.Helper()
	main = repoDir(t)
	admin = filepath.Join(main, ".git", "worktrees", "wt")
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	worktree = t.TempDir()
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+admin+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return main, admin, worktree
}

func repoDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	for _, name := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(gitDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestImplementerGateRefusesGitCommitInTheCurrentRepository(t *testing.T) {
	workspace := repoDir(t)
	other := repoDir(t)
	gate := implementerGate(workspace, nil)
	commands := []string{
		`git commit -m "msg"`,
		`git add -A && git commit -m "msg"`,
		`git -c user.name=t commit -m "msg"`,
		`git -C . commit -m "msg"`,
		`git -C "" commit -m "msg"`,
		`git -C ` + workspace + ` commit -m "msg"`,
		`git --git-dir=.git commit -m "msg"`,
		`git --work-tree=` + other + ` commit -m "msg"`,
		`git commit-tree HEAD^{tree} -m "msg"`,
		`git -c alias.co=commit co`,
		`git -c 'alias.co=!status' co`,
		`sh -c 'git commit -m "msg"'`,
		`bash -c 'git commit -m "msg"'`,
		`env git commit -m "msg"`,
		`env -S 'git commit -m "msg"'`,
		`env -S 'FOO=bar git commit -m "msg"'`,
		`env -S git commit -m "msg"`,
		`env GIT_AUTHOR_NAME=x timeout 5 git commit -m "msg"`,
		`env GIT_AUTHOR_NAME=x sh -c 'git commit -m m'`,
		`env -S 'git "commit" -m m'`,
		`env -S 'sh -c "git commit"'`,
		`env -u git GIT_PAGER=cat git commit -m "msg"`,
		`GIT_DIR=` + other + `/.git git -C ` + other + ` commit -m "msg"`,
		`export GIT_DIR=` + other + `/.git; git -C ` + other + ` commit -m "msg"`,
		`env GIT_DIR=` + other + `/.git git -C ` + other + ` commit -m "msg"`,
		`GIT_WORK_TREE=` + other + ` git -C ` + other + ` commit -m "msg"`,
		`git --git-dir=$PWD/.git commit -m "msg"`,
		`git --git-dir ~/ws/.git commit -m "msg"`,
		`git -C "$DIR" commit -m "msg"`,
		`git --git-dir="$DIR" commit -m "msg"`,
		`git -C ` + filepath.Join(filepath.VolumeName(workspace)+string(filepath.Separator), "endmin-implement-empty-"+filepath.Base(workspace)) + ` commit -m "msg"`,
		`git --git-dir ` + other + `/missing commit -m "msg"`,
	}
	for _, command := range commands {
		if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
			t.Errorf("%q = %v, want errImplementerCommit so endmin can review and commit the changes", command, err)
		}
	}
}

func TestImplementerGateRefusesGitCommitWhenTheGitEntryIsNotARepository(t *testing.T) {
	workspace := repoDir(t)
	stray := filepath.Join(workspace, "stray")
	if err := os.MkdirAll(filepath.Join(stray, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	gate := implementerGate(workspace, nil)
	command := `git -C ` + stray + ` commit -m "msg"`
	if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
		t.Errorf("%q = %v, want errImplementerCommit because a .git directory without HEAD and objects does not prove the target is another repository", command, err)
	}
}

func TestImplementerGateRefusesGitCommitBelowAStrayGitDirectory(t *testing.T) {
	workspace := repoDir(t)
	stray := filepath.Join(workspace, "stray")
	if err := os.MkdirAll(filepath.Join(stray, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(stray, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	gate := implementerGate(workspace, nil)
	command := `git -C ` + child + ` commit -m "msg"`
	if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
		t.Errorf("%q = %v, want errImplementerCommit because the child of a stray .git directory proves no other repository", command, err)
	}
}

func TestImplementerGateRefusesGitCommitInARepositoryBelowAMalformedGitFile(t *testing.T) {
	other := repoDir(t)
	sub := filepath.Join(other, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, ".git"), []byte("not a gitdir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gate := implementerGate(repoDir(t), nil)
	command := `git -C ` + sub + ` commit -m "msg"`
	if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
		t.Errorf("%q = %v, want errImplementerCommit because a malformed .git file does not prove the target is another repository", command, err)
	}
}

func TestImplementerGateRefusesGitCommitInAnOuterRepositoryBelowAStrayGitDirectory(t *testing.T) {
	outer := repoDir(t)
	workspace := filepath.Join(outer, "sub")
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	gate := implementerGate(workspace, nil)
	command := `git -C .. commit -m "msg"`
	if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
		t.Errorf("%q = %v, want errImplementerCommit because git skips the stray .git directory and commits in the outer repository", command, err)
	}
}

func TestImplementerGateRefusesGitCommitBelowAGitDirectoryWithoutRefs(t *testing.T) {
	workspace := repoDir(t)
	child := filepath.Join(workspace, "sub")
	gitDir := filepath.Join(child, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gate := implementerGate(workspace, nil)
	command := `git -C ` + child + ` commit -m "msg"`
	if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
		t.Errorf("%q = %v, want errImplementerCommit because a .git directory without refs is not a repository", command, err)
	}
}

func TestImplementerGateRefusesGitCommitInBackground(t *testing.T) {
	args, err := json.Marshal(struct {
		Action string   `json:"action"`
		Argv   []string `json:"argv"`
	}{toolloop.BackgroundStart, []string{"git", "commit", "-m", "msg"}})
	if err != nil {
		t.Fatal(err)
	}
	call := llm.ToolCall{Name: toolloop.BackgroundToolName, Arguments: string(args)}
	gate := implementerGate(repoDir(t), nil)
	if err := gate(t.Context(), call); err != errImplementerCommit {
		t.Errorf("background git commit = %v, want errImplementerCommit so background cannot bypass the gate", err)
	}
}

func TestImplementerGateRefusesGitCommitWhenTargetRepoSharesWorkspaceOrAddDir(t *testing.T) {
	workspace := repoDir(t)
	sub := filepath.Join(workspace, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	addDir := repoDir(t)
	gate := implementerGate(sub, []string{addDir})
	commands := []string{
		`git -C .. commit -m "msg"`,
		`git --git-dir=.git -C .. commit -m "msg"`,
		`git -C ` + workspace + ` commit -m "msg"`,
		`git -C ` + addDir + ` commit -m "msg"`,
		`git --git-dir ` + addDir + `/.git commit -m "msg"`,
	}
	for _, command := range commands {
		if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
			t.Errorf("%q = %v, want errImplementerCommit because the target is the workspace or an additional directory repository", command, err)
		}
	}
}

func TestImplementerGateRefusesGitCommitThroughALinkedWorktreeGitDir(t *testing.T) {
	main, admin, worktree := linkedWorktree(t)
	gate := implementerGate(worktree, nil)
	commands := []string{
		`git --git-dir ` + admin + ` commit -m "msg"`,
		`git -C ` + main + ` commit -m "msg"`,
	}
	for _, command := range commands {
		if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
			t.Errorf("%q = %v, want errImplementerCommit because the linked worktree and main repository share one repository", command, err)
		}
	}
}

func TestImplementerGateRefusesEnvWrappedCommit(t *testing.T) {
	workspace := repoDir(t)
	other := repoDir(t)
	gate := implementerGate(workspace, nil)
	commands := []string{
		`env GIT_PAGER=cat sh -c 'git -c user.name=t commit -m m'`,
		`env GIT_PAGER=cat sh -c "git commit -m $MSG"`,
		`env GIT_PAGER=cat sh -c 'git commit -m m' git`,
		`env -S '-i git commit -m m'`,
		`env -S 'timeout 5' git commit -m m`,
		`env -vS 'git commit -m m'`,
		`/usr/bin/env git commit -m m`,
		`env FOO=bar git -C ` + other + ` commit -m "msg"`,
		`env -S git -C ` + other + ` commit -m "msg"`,
	}
	for _, command := range commands {
		if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
			t.Errorf("%q = %v, want errImplementerCommit because env can reshape the command into a commit", command, err)
		}
	}
}

func TestImplementerGateRefusesGitCommitThroughASymlinkedTarget(t *testing.T) {
	workspace := repoDir(t)
	sub := filepath.Join(workspace, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	other := repoDir(t)
	link := filepath.Join(other, "link")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	gate := implementerGate(workspace, nil)
	commands := []string{
		`git -C ` + link + ` commit -m "msg"`,
		`git -C ` + link + `/.. commit -m "msg"`,
		`git -C ` + link + ` -C .. commit -m "msg"`,
		`git --git-dir ` + link + `/../.git commit -m "msg"`,
	}
	for _, command := range commands {
		if err := gate(t.Context(), shellScriptCall(t, command)); err != errImplementerCommit {
			t.Errorf("%q = %v, want errImplementerCommit because the real path is inside the workspace repository", command, err)
		}
	}
}

func TestImplementerGateAllowsGitCommitInAnotherRepository(t *testing.T) {
	workspace := repoDir(t)
	other := filepath.ToSlash(repoDir(t))
	gate := implementerGate(workspace, nil)
	commands := []string{
		`git -C ` + other + ` commit -m "msg"`,
		`git --git-dir ` + other + `/.git commit -m "msg"`,
		`git --git-dir=.git -C ` + other + ` commit -m "msg"`,
		`sh -c 'git -C ` + other + ` commit -m "msg"'`,
	}
	for _, command := range commands {
		if err := gate(t.Context(), shellScriptCall(t, command)); err != nil {
			t.Errorf("%q = %v, want nil because it does not commit in the workspace repository", command, err)
		}
	}
}

func TestImplementerGateAllowsOtherCommandsAndTools(t *testing.T) {
	workspace := repoDir(t)
	gate := implementerGate(workspace, nil)
	for _, command := range []string{"git status", "go test ./...", `git -C "$DIR" status`, `git status "unterminated`, `git add .env`} {
		if err := gate(t.Context(), shellScriptCall(t, command)); err != nil {
			t.Errorf("%q = %v, want nil", command, err)
		}
	}
	call := llm.ToolCall{Name: toolloop.EditFileToolName, Arguments: `{"path":"a.go","old":"x","new":"y"}`}
	if err := gate(t.Context(), call); err != nil {
		t.Errorf("edit_file = %v, want nil for a tool that runs no program", err)
	}
}

func TestImplementerGateRefusesACommitByRunProgramWhereItRuns(t *testing.T) {
	workspace, other := repoDir(t), repoDir(t)
	gate := implementerGate(workspace, nil)
	commit := func(cwd string) error {
		args, err := json.Marshal(struct {
			Argv []string `json:"argv"`
			Cwd  string   `json:"cwd"`
		}{[]string{"git", "commit", "-m", "msg"}, cwd})
		if err != nil {
			t.Fatal(err)
		}
		return gate(t.Context(), llm.ToolCall{Name: toolloop.RunProgramToolName, Arguments: string(args)})
	}
	if err := commit(""); err != errImplementerCommit {
		t.Errorf("a commit in the workspace = %v, want errImplementerCommit", err)
	}
	if err := commit(other); err != nil {
		t.Errorf("a commit with cwd in another repository = %v, want nil", err)
	}
}

func TestAPassingCheckRunByRunProgramClearsTheGate(t *testing.T) {
	checked := &ProjectChecked{pending: true}
	checked.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "c", Name: toolloop.RunProgramToolName, Text: `{"argv":["go","test","./..."]}`})
	checked.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "c", Name: toolloop.RunProgramToolName, Text: "ok\nexit code: 0"})
	if checked.pending {
		t.Error("the edits are still unchecked, want go test run by run_program to count")
	}
}

func TestImplementerPromptForbidsCommits(t *testing.T) {
	prompt := ImplementerPrompt("task", "plan", "instructions")
	if strings.Contains(prompt, "unless the task says so") {
		t.Fatal("ImplementerPrompt allows commits when the task says so, want commits always refused")
	}
	if !strings.Contains(prompt, "Never commit, push, or switch branches; endmin commits finished runs.") {
		t.Fatal("ImplementerPrompt does not say that endmin commits finished runs, want the commit refusal")
	}
}

func TestProgramResultsThatDoNotProveAPassingCheckKeepTheGate(t *testing.T) {
	cases := []struct {
		command string
		result  string
		failed  bool
	}{
		{"go test ./...", "FAIL\nexit code: 1", false},
		{"go test ./...", "ok\nexit code: 0", true},
		{"gofmt -w .", "exit code: 0", false},
		{"ruff format .", "exit code: 0", false},
		{"ruff format src", "exit code: 0", false},
		{"ruff --version", "exit code: 0", false},
		{"ruff clean", "exit code: 0", false},
		{"uv run ruff format .", "exit code: 0", false},
		{"uv run ruff clean", "exit code: 0", false},
		{"go test -run TestTypo ./...", "ok  \tpkg/a\t0.1s [no tests to run]\n?   \tpkg/b\t[no test files]\nexit code: 0", false},
		{"echo ok", "ok\nexit code: 0", false},
		{"go version", "go version go1.24\nexit code: 0", false},
		{"pytest --version", "pytest 8.0\nexit code: 0", false},
		{"pytest --collect-only", "collected 0 items\nexit code: 0", false},
		{"pytest --co", "collected 0 items\nexit code: 0", false},
		{"pytest -q --version", "pytest 8.0\nexit code: 0", false},
		{"python -m pytest --version", "pytest 8.0\nexit code: 0", false},
		{"uv run pytest --collect-only", "collected 0 items\nexit code: 0", false},
		{"tsc --version", "Version 5.5.0\nexit code: 0", false},
		{"mypy --help", "usage: mypy\nexit code: 0", false},
		{"uv run mypy --help", "usage: mypy\nexit code: 0", false},
		{"go test -list . ./...", "TestX\nexit code: 0", false},
		{"go test -list=. ./...", "TestX\nexit code: 0", false},
		{"go test -h", "usage: go test\nexit code: 0", false},
	}
	for _, tc := range cases {
		g := &ProjectChecked{}
		observeGoEdit(g, "e1")
		observeRun(g, "b1", tc.command, tc.result, tc.failed)
		if g.problem() == nil {
			t.Fatalf("%q with %q cleared the gate", tc.command, tc.result)
		}
	}
}

func TestAShellScriptNeverCountsAsAPassingCheck(t *testing.T) {
	for _, script := range []string{"go test ./... | tail -n 5", "go test ./... || true", "go test ./...; echo ok"} {
		g := &ProjectChecked{}
		observeGoEdit(g, "e1")
		args := programArgs("sh", "-c", script)
		g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "c", Name: toolloop.RunProgramToolName, Text: args})
		g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "c", Name: toolloop.RunProgramToolName, Text: "ok\nexit code: 0"})
		if g.problem() == nil {
			t.Errorf("sh -c %q cleared the gate, want only a check run directly to count", script)
		}
	}
}

func TestImplementerGateRefusesADirectGitCommitArgv(t *testing.T) {
	workspace, other, addDir := repoDir(t), repoDir(t), repoDir(t)
	sub := filepath.Join(workspace, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(other, "link")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	gate := implementerGate(workspace, []string{addDir})
	cases := [][]string{
		{"git", "commit", "-m", `"msg`},
		{"git", "--git-dir=.git", "commit", "-m", "msg"},
		{"git", "-C", other, "--git-dir", workspace + "/.git", "commit", "-m", "msg"},
		{"git", "-c", "alias.co=commit", "co"},
		{"git", "-c", "alias.co=!status", "co"},
		{"git", "commit-tree", "HEAD^{tree}", "-m", "msg"},
		{"git", "-C", link, "commit", "-m", "msg"},
		{"git", "--git-dir", link + "/../.git", "commit", "-m", "msg"},
		{"git", "-C", addDir, "commit", "-m", "msg"},
		{"git", "--git-dir", addDir + "/.git", "commit", "-m", "msg"},
	}
	for _, argv := range cases {
		if err := gate(t.Context(), argvCall(t, argv...)); err != errImplementerCommit {
			t.Errorf("%q = %v, want errImplementerCommit because it commits in a repository of the run", argv, err)
		}
	}
}

func TestImplementerGateRefusesADirectCommitThroughALinkedWorktree(t *testing.T) {
	main, admin, worktree := linkedWorktree(t)
	gate := implementerGate(worktree, nil)
	cases := [][]string{
		{"git", "--git-dir", admin, "commit", "-m", "msg"},
		{"git", "-C", main, "commit", "-m", "msg"},
	}
	for _, argv := range cases {
		if err := gate(t.Context(), argvCall(t, argv...)); err != errImplementerCommit {
			t.Errorf("%q = %v, want errImplementerCommit because the linked worktree and main repository share one repository", argv, err)
		}
	}
}

func TestImplementerGateRefusesABackgroundCommitTargetingTheRepository(t *testing.T) {
	workspace, other := repoDir(t), repoDir(t)
	gate := implementerGate(workspace, nil)
	argv := []string{"git", "commit", "-m", "msg"}
	cases := []programInput{
		{Action: toolloop.BackgroundStart, Argv: argv, Cwd: workspace},
		{Action: toolloop.BackgroundStart, Argv: argv, Cwd: other, Env: map[string]string{"GIT_DIR": workspace + "/.git"}},
	}
	for _, args := range cases {
		call := toolCall(t, toolloop.BackgroundToolName, args)
		if err := gate(t.Context(), call); err != errImplementerCommit {
			t.Errorf("background %s = %v, want errImplementerCommit because cwd or env reaches the workspace repository", call.Arguments, err)
		}
	}
}

func TestImplementerGateAllowsABackgroundCommitWithCwdInAnotherRepository(t *testing.T) {
	gate := implementerGate(repoDir(t), nil)
	call := toolCall(t, toolloop.BackgroundToolName, programInput{
		Action: toolloop.BackgroundStart, Argv: []string{"git", "commit", "-m", "msg"}, Cwd: repoDir(t),
	})
	if err := gate(t.Context(), call); err != nil {
		t.Errorf("background %s = %v, want nil because cwd is another repository", call.Arguments, err)
	}
}

func TestImplementerGateRefusesAnUnparsableCommandThatNamesAGitCommit(t *testing.T) {
	gate := implementerGate(repoDir(t), nil)
	call := toolCall(t, toolloop.RunProgramToolName, programInput{Command: `git commit -m "msg`})
	if err := gate(t.Context(), call); err != errImplementerCommit {
		t.Errorf("%s = %v, want errImplementerCommit because a command the parser rejects cannot be proven safe", call.Arguments, err)
	}
}

func TestImplementerGateAllowsAnUnparsableCommandWithoutAGitCommit(t *testing.T) {
	gate := implementerGate(repoDir(t), nil)
	call := toolCall(t, toolloop.RunProgramToolName, programInput{Command: `git status "unterminated`})
	if err := gate(t.Context(), call); err != nil {
		t.Errorf("%s = %v, want nil because it names no git commit", call.Arguments, err)
	}
}

func TestImplementerGateRefusesACommitNamedByArgvAndEnv(t *testing.T) {
	workspace, other := repoDir(t), repoDir(t)
	gate := implementerGate(workspace, nil)
	cases := []map[string]any{
		{"argv": []string{"git", "-C", workspace, "commit", "-m", "msg"}},
		{"argv": []string{"env", "git", "commit", "-m", "msg"}},
		{"argv": []string{"env", "-S", "git commit -m msg"}},
		{"argv": []string{"git", "-C", other, "commit", "-m", "msg"}, "env": map[string]string{"GIT_DIR": workspace + "/.git"}},
		{"argv": []string{"git", "-C", other, "commit", "-m", "msg"}, "env": map[string]string{"GIT_WORK_TREE": workspace}},
	}
	for _, call := range cases {
		args, err := json.Marshal(call)
		if err != nil {
			t.Fatal(err)
		}
		if err := gate(t.Context(), llm.ToolCall{Name: toolloop.RunProgramToolName, Arguments: string(args)}); err != errImplementerCommit {
			t.Errorf("%s = %v, want errImplementerCommit because argv and env can reach the workspace repository", args, err)
		}
	}
}
