package implement

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

func observeBash(g *projectChecked, id, command, result string, failed bool) {
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: id, Name: toolloop.BashToolName, Text: fmt.Sprintf(`{"command":%q}`, command)})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: id, Name: toolloop.BashToolName, Text: result, Failed: failed})
}

func observeGoEdit(g *projectChecked, id string) {
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: id, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
}

func TestAPassThatChangedGoAfterItsLastPassingCheckIsSentBackOnce(t *testing.T) {
	g := &projectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go","old":"x","new":"y"}`})
	if g.problem() == nil {
		t.Fatal("an unchecked Go edit was not sent back")
	}
	if g.problem() != nil {
		t.Fatal("it was sent back twice")
	}
	g = &projectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, Name: toolloop.ProjectCheckToolName, Text: "go build ./...: pass"})
	if g.problem() != nil {
		t.Fatal("a checked edit was sent back")
	}
	g = &projectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, Name: toolloop.ProjectCheckToolName, Text: "go test ./...: FAIL\n--- FAIL: TestX"})
	if g.problem() == nil {
		t.Fatal("a failing check counted as passing")
	}
}

func TestProjectGateTracksSourcePathsAndInlineWrites(t *testing.T) {
	for _, path := range []string{"calc.py", "src/main.rs", "lib/math.ts"} {
		g := &projectChecked{}
		g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.WriteToolName, Text: `{"path":"` + path + `"}`})
		if g.problem() == nil {
			t.Fatalf("%s was not checked", path)
		}
	}
	g := &projectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.RunScriptToolName, Text: `{"write":true}`})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, Name: toolloop.ProjectCheckToolName, Text: "pytest: no tests ran"})
	if g.problem() == nil {
		t.Fatal("an empty test selection cleared the gate")
	}
}

func TestPassingNativeCheckCommandsThroughBashClearTheGate(t *testing.T) {
	for _, command := range []string{"go test ./...", "CGO_ENABLED=0 go vet ./... 2>&1", "go test ./... >/dev/null", "gofmt -l . && go test ./...", "go test -run 'TestFoo' ./...", "pytest -q", "python3 -m pytest", "ruff check .", "uv run ruff check .", "mypy src", "tsc --noEmit", "npm test", "npm run typecheck"} {
		g := &projectChecked{}
		observeGoEdit(g, "e1")
		observeBash(g, "b1", command, "ok\nexit code: 0", false)
		if g.problem() != nil {
			t.Fatalf("%q did not count as a passing check", command)
		}
	}
}

func TestABashGoTestThatRunsATestInOnePackageClearsTheGate(t *testing.T) {
	g := &projectChecked{}
	observeGoEdit(g, "e1")
	observeBash(g, "b1", "go test -run TestX ./...", "ok  \tpkg/a\t0.1s [no tests to run]\nok  \tpkg/c\t0.2s\nexit code: 0", false)
	if g.pending {
		t.Fatal("a bash go test that ran a test in one package did not clear the gate")
	}
}

func TestEditAfterAPassingBashCheckReArmsTheGate(t *testing.T) {
	g := &projectChecked{}
	observeGoEdit(g, "e1")
	observeBash(g, "b1", "go test ./...", "ok\nexit code: 0", false)
	if g.pending {
		t.Fatal("the passing bash check did not clear the gate")
	}
	observeGoEdit(g, "e2")
	if g.problem() == nil {
		t.Fatal("an edit after a passing bash check was not sent back")
	}
}

func TestABashCheckStartedBeforeAnEditCannotClearTheGate(t *testing.T) {
	g := &projectChecked{}
	observeGoEdit(g, "e1")
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "b1", Name: toolloop.BashToolName, Text: `{"command":"go test ./..."}`})
	observeGoEdit(g, "e2")
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "b1", Name: toolloop.BashToolName, Text: "ok\nexit code: 0"})
	if g.problem() == nil {
		t.Fatal("a bash check started before an edit cleared the gate")
	}
}

func bashCommandCall(t *testing.T, command string) llm.ToolCall {
	t.Helper()
	args, err := json.Marshal(struct {
		Command string `json:"command"`
	}{command})
	if err != nil {
		t.Fatal(err)
	}
	return llm.ToolCall{Name: toolloop.BashToolName, Arguments: string(args)}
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
		`git -C ` + t.TempDir() + ` commit -m "msg"`,
		`git --git-dir ` + other + `/missing commit -m "msg"`,
		`git commit -m "msg`,
	}
	for _, command := range commands {
		if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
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
	if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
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
	if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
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
	if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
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
	if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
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
	if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
		t.Errorf("%q = %v, want errImplementerCommit because a .git directory without refs is not a repository", command, err)
	}
}

func TestImplementerGateRefusesGitCommitInBackground(t *testing.T) {
	args, err := json.Marshal(struct {
		Action  string `json:"action"`
		Command string `json:"command"`
	}{toolloop.BackgroundStart, `git commit -m "msg"`})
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
		if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
			t.Errorf("%q = %v, want errImplementerCommit because the target is the workspace or an additional directory repository", command, err)
		}
	}
}

func TestImplementerGateRefusesGitCommitThroughALinkedWorktreeGitDir(t *testing.T) {
	main := repoDir(t)
	admin := filepath.Join(main, ".git", "worktrees", "wt")
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	worktree := t.TempDir()
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+admin+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gate := implementerGate(worktree, nil)
	commands := []string{
		`git --git-dir ` + admin + ` commit -m "msg"`,
		`git -C ` + main + ` commit -m "msg"`,
	}
	for _, command := range commands {
		if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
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
		if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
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
		if err := gate(t.Context(), bashCommandCall(t, command)); err != errImplementerCommit {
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
		if err := gate(t.Context(), bashCommandCall(t, command)); err != nil {
			t.Errorf("%q = %v, want nil because it does not commit in the workspace repository", command, err)
		}
	}
}

func TestImplementerGateAllowsOtherBashCommandsAndTools(t *testing.T) {
	workspace := repoDir(t)
	gate := implementerGate(workspace, nil)
	for _, command := range []string{"git status", "go test ./...", `git -C "$DIR" status`, `git status "unterminated`, `git add .env`} {
		if err := gate(t.Context(), bashCommandCall(t, command)); err != nil {
			t.Errorf("bash %q = %v, want nil", command, err)
		}
	}
	call := llm.ToolCall{Name: toolloop.EditFileToolName, Arguments: `{"path":"a.go","old":"x","new":"y"}`}
	if err := gate(t.Context(), call); err != nil {
		t.Errorf("edit_file = %v, want nil for a non-bash tool", err)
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

func TestBashResultsThatDoNotProveAPassingCheckKeepTheGate(t *testing.T) {
	cases := []struct {
		command string
		result  string
		failed  bool
	}{
		{"go test ./...", "FAIL\nexit code: 1", false},
		{"go test ./...", "ok\nexit code: 0", true},
		{"go test ./... | tail -n 5", "ok\nexit code: 0", false},
		{"go test ./...", "pipeline exit codes: 1 0 (an earlier stage failed; the exit code is the last stage's)\nexit code: 0", false},
		{"go test ./...", "ok\nexit code: 0\npipeline exit codes: 1 0 (an earlier stage failed; the exit code is the last stage's)", false},
		{"go test ./... || true", "ok\nexit code: 0", false},
		{"go test ./...; echo ok", "ok\nexit code: 0", false},
		{"go test ./... > out.txt", "ok\nexit code: 0", false},
		{"go test ./... >& out.txt", "ok\nexit code: 0", false},
		{"! go test ./...", "ok\nexit code: 0", false},
		{"gofmt -w .", "exit code: 0", false},
		{"ruff format .", "exit code: 0", false},
		{"ruff \"format\" .", "exit code: 0", false},
		{"ruff --version", "exit code: 0", false},
		{"ruff clean", "exit code: 0", false},
		{"uv run ruff format .", "exit code: 0", false},
		{"uv run ruff clean", "exit code: 0", false},
		{"go test -run TestTypo ./...", "ok  \tpkg/a\t0.1s [no tests to run]\n?   \tpkg/b\t[no test files]\nexit code: 0", false},
		{"$CMD && go test ./...", "ok\nexit code: 0", false},
		{"exit 0 && go test ./...", "ok\nexit code: 0", false},
		{"echo ok", "ok\nexit code: 0", false},
		{"go version", "go version go1.24\nexit code: 0", false},
		{"pytest --version", "pytest 8.0\nexit code: 0", false},
		{"pytest --collect-only", "collected 0 items\nexit code: 0", false},
		{"pytest --co", "collected 0 items\nexit code: 0", false},
		{"pytest \"--version\"", "pytest 8.0\nexit code: 0", false},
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
		g := &projectChecked{}
		observeGoEdit(g, "e1")
		observeBash(g, "b1", tc.command, tc.result, tc.failed)
		if g.problem() == nil {
			t.Fatalf("%q with %q cleared the gate", tc.command, tc.result)
		}
	}
}
