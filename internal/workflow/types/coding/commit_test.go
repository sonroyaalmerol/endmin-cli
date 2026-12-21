package coding

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// inRepository is an engine with a run in Execute, in a Git repository whose
// commits start with a type, and a file that was uncommitted before the run.
func inRepository(t *testing.T) (*Engine, spec.Marker, func(name, text string)) {
	t.Helper()
	agent, cwd := t.TempDir(), t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(name, text string) {
		path := filepath.Join(cwd, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("README", "x\n")
	git("add", "README")
	git("commit", "-q", "-m", "feat: start")
	git("commit", "-q", "--allow-empty", "-m", "fix(core): keep going")
	write("mine.txt", "the user's own work\n")
	host := testkit.NewFakePorts(agent, cwd)
	env := append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	runner := execrun.Runner{Env: env}
	e := New(host, runner, nil, Config{AgentDir: agent, Env: env})
	id, _, err := e.store.CreateRun(workflow.CreateRunOpts{Cwd: cwd, Task: "add a cache"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.SaveState(id, workflow.State{Stage: workflow.StageExecute, SessionID: host.SessionID()}); err != nil {
		t.Fatal(err)
	}
	marker := spec.Marker{ID: id, Stage: workflow.StageExecute}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	host.AppendEntry(workflow.MarkerType, json.RawMessage(raw))
	if err := e.recordBaseline(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	return e, marker, write
}

func TestADoneRunIsCommittedInTheCommitsItLists(t *testing.T) {
	e, marker, write := inRepository(t)
	write("cache/cache.go", "package cache\n")
	write("cache/cache_test.go", "package cache\n")
	write("docs/cache.md", "# Cache\n")
	ctx := t.Context()
	problem := func(markdown string) string {
		got, _ := e.commitProblem(ctx, marker, workflow.OutcomeDone, markdown)
		return got
	}
	if got := problem("## Changes\nx\n"); !strings.Contains(got, "cache/cache.go") || strings.Contains(got, "mine.txt") {
		t.Fatalf("a done run without commits: %q", got)
	}
	if got := problem("## Commits\n- Add a cache | cache/cache.go, cache/cache_test.go, docs/cache.md\n"); !strings.Contains(got, "type and a colon") {
		t.Fatalf("a message in another style: %q", got)
	}
	if got := problem("## Commits\n- feat(cache): add a cache, generated with Claude | cache/cache.go, cache/cache_test.go, docs/cache.md\n"); !strings.Contains(got, "names no model") {
		t.Fatalf("an attribution: %q", got)
	}
	if got := problem("## Commits\n- feat(cache): add a cache | cache/cache.go, cache/cache_test.go\n"); !strings.Contains(got, "docs/cache.md") {
		t.Fatalf("a file in no commit: %q", got)
	}
	if got := problem("## Commits\n- feat(cache): add a cache | cache/cache.go, mine.txt, cache/cache_test.go, docs/cache.md\n"); !strings.Contains(got, "mine.txt") {
		t.Fatalf("a file from before the run: %q", got)
	}
	handoff := "## Changes\nx\n\n## Commits\n- feat(cache): add a cache | cache/cache.go, cache/cache_test.go\n- docs: describe the cache | docs/cache.md\n"
	if got := problem(handoff); got != "" {
		t.Fatal(got)
	}
	if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, workflow.StageExecute), []byte(handoff), 0o600); err != nil {
		t.Fatal(err)
	}
	e.commitRun(ctx, marker)
	log := gitIn(t, e.host.Cwd(), "log", "--format=%s", "--name-only", "-2")
	if want := "docs: describe the cache\n\ndocs/cache.md\nfeat(cache): add a cache\n\ncache/cache.go\ncache/cache_test.go\n"; log != want {
		t.Fatalf("log =\n%s\nwant\n%s", log, want)
	}
	if status := gitIn(t, e.host.Cwd(), "status", "--porcelain"); strings.TrimSpace(status) != "?? mine.txt" {
		t.Fatalf("left %q", status)
	}
}

func TestACommitTooLargeToReadIsAcceptedWithANote(t *testing.T) {
	e, marker, write := inRepository(t)
	write("a.go", strings.Repeat("a\n", 300))
	write("b.go", strings.Repeat("b\n", 300))
	problem, note := e.commitProblem(t.Context(), marker, workflow.OutcomeDone, "## Commits\n- feat: add both | a.go, b.go\n")
	if problem != "" || !strings.Contains(note, "600 lines") {
		t.Fatalf("a commit of 600 lines: problem %q, note %q", problem, note)
	}
	if problem, note := e.commitProblem(t.Context(), marker, workflow.OutcomeDone, "## Commits\n- feat: add a | a.go\n- feat: add b | b.go\n"); problem != "" || note != "" {
		t.Fatalf("problem %q, note %q", problem, note)
	}
}

func TestCommitEntriesMayBeDirectoriesAndGlobs(t *testing.T) {
	changed := []string{"internal/ui/tui/a.go", "internal/ui/web/b.go", "internal/ui/doc.go", "internal/git/c.go", "internal/git/doc.go", "Taskfile.yml"}
	commits, problem := placeCommits([]commit{
		{message: "refactor: nest the ui", files: []string{"internal/ui/"}},
		{message: "refactor: the web ui", files: []string{"internal/ui/web/**"}},
		{message: "docs: package docs", files: []string{"internal/*/doc.go", "internal/git/doc.go"}},
		{message: "refactor: move git", files: []string{"internal/git", "Taskfile.yml"}},
	}, changed)
	if problem != "" {
		t.Fatal(problem)
	}
	got := map[string][]string{}
	for _, c := range commits {
		got[c.message] = c.files
	}
	want := map[string][]string{
		"refactor: nest the ui": {"internal/ui/tui/a.go"},
		"refactor: the web ui":  {"internal/ui/web/b.go"},
		"docs: package docs":    {"internal/ui/doc.go", "internal/git/doc.go"},
		"refactor: move git":    {"internal/git/c.go", "Taskfile.yml"},
	}
	for message, files := range want {
		if !slices.Equal(got[message], files) {
			t.Fatalf("%s = %q, want %q (all %v)", message, got[message], files, got)
		}
	}
	if _, problem := placeCommits([]commit{{message: "x", files: []string{"cmd/", "go.mod"}}}, changed); !strings.Contains(problem, "cmd/, go.mod") || !strings.Contains(problem, changed[0]) {
		t.Fatalf("entries that match nothing: %q, want both named with the files changed", problem)
	}
	if _, problem := placeCommits([]commit{{message: "x", files: []string{"Taskfile.yml"}}, {message: "y", files: []string{"Taskfile.yml"}}}, changed); !strings.Contains(problem, "more than one") {
		t.Fatalf("a file named twice: %q", problem)
	}
}

func TestADoneRunCommitsWhatADirectoryEntryCovers(t *testing.T) {
	e, marker, write := inRepository(t)
	write("cache/cache.go", "package cache\n")
	write("cache/cache_test.go", "package cache\n")
	ctx := t.Context()
	handoff := "## Changes\nx\n\n## Commits\n- feat(cache): add a cache | cache/\n"
	if problem, _ := e.commitProblem(ctx, marker, workflow.OutcomeDone, handoff); problem != "" {
		t.Fatal(problem)
	}
	if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, workflow.StageExecute), []byte(handoff), 0o600); err != nil {
		t.Fatal(err)
	}
	e.commitRun(ctx, marker)
	if log := gitIn(t, e.host.Cwd(), "log", "--format=%s", "--name-only", "-1"); log != "feat(cache): add a cache\n\ncache/cache.go\ncache/cache_test.go\n" {
		t.Fatalf("log = %q", log)
	}
}

func TestFilesOthersChangeBetweenPassesAreNotTheRuns(t *testing.T) {
	e, marker, write := inRepository(t)
	ctx := t.Context()
	if err := e.beginRun(ctx, marker.ID); err != nil || e.touched(marker.ID) != nil {
		t.Fatalf("a run noted before its touched note began keeps none: %v, %v", err, e.touched(marker.ID))
	}
	fresh, _, err := e.store.CreateRun(workflow.CreateRunOpts{Cwd: e.host.Cwd(), Task: "add a cache"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.beginRun(ctx, fresh); err != nil || e.touched(fresh) == nil {
		t.Fatalf("a new run begins its touched note: %v", err)
	}
	pass := e.watchPass(ctx, fresh)
	write("cache/cache.go", "package cache\n")
	pass.done(ctx)
	write("other.md", "another agent's work\n")
	pass = e.watchPass(ctx, fresh)
	write("cache/cache_test.go", "package cache\n")
	pass.done(ctx)
	files, err := e.ownFiles(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"cache/cache.go", "cache/cache_test.go"}; !slices.Equal(files, want) {
		t.Fatalf("run files = %v, want %v", files, want)
	}
	if files, _ := e.ownFiles(ctx, marker.ID); !slices.Contains(files, "other.md") {
		t.Fatalf("a run without a touched note counts every change: %v", files)
	}
}

func TestAProgramAPassBuiltIsToldOfAndNotCommitted(t *testing.T) {
	e, marker, write := inRepository(t)
	ctx := t.Context()
	run, _, err := e.store.CreateRun(workflow.CreateRunOpts{Cwd: e.host.Cwd(), Task: "add a cache"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.beginRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	pass := e.watchPass(ctx, run)
	write("cache/cache.go", "package cache\n")
	write("sgl", "\x7fELF\x02\x01\x01")
	changed := pass.done(ctx)
	if left := e.builtLeft(ctx, changed); !strings.Contains(left, ": sgl.") || strings.Contains(left, "cache.go") {
		t.Fatalf("told %q of %v", left, changed)
	}
	marker.ID = run
	if problem, _ := e.commitProblem(ctx, marker, workflow.OutcomeDone, "## Commits\n- feat(cache): add a cache | cache/\n"); problem != "" {
		t.Fatalf("the handoff has to place the program: %s", problem)
	}
	gitIn(t, e.host.Cwd(), "add", "sgl")
	if left := e.builtLeft(ctx, changed); left != "" {
		t.Fatalf("told of a program the user tracks: %q", left)
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

func TestARecoveryPassCannotEndARunWithUncommittedChanges(t *testing.T) {
	e, marker, write := inRepository(t)
	ctx := t.Context()
	research := spec.Marker{ID: marker.ID, Stage: workflow.StageResearch}
	recovering := workflow.State{Stage: workflow.StageResearch, Recoveries: 1}
	if got := e.unfinishedRecovery(ctx, research, recovering, workflow.OutcomeDone); got != "" {
		t.Fatalf("nothing changed yet: %q", got)
	}
	write("cache/cache.go", "package cache\n")
	if got := e.unfinishedRecovery(ctx, research, recovering, workflow.OutcomeDone); !strings.Contains(got, "1 changed files") {
		t.Fatalf("a recovery that ends uncommitted work: %q", got)
	}
	if got := e.unfinishedRecovery(ctx, research, recovering, workflow.OutcomeAdvance); got != "" {
		t.Fatalf("advance goes on to Execute: %q", got)
	}
	if got := e.unfinishedRecovery(ctx, research, workflow.State{Stage: workflow.StageResearch}, workflow.OutcomeDone); got != "" {
		t.Fatalf("a first Research may end the run: %q", got)
	}
}

func TestABlockedExecuteCannotListCommits(t *testing.T) {
	execute := spec.Marker{ID: "run-x", Stage: workflow.StageExecute}
	listed := "## Changes\nAll steps done.\n\n## Commits\n- refactor: nest packages | internal/\n"
	if got := blockedWithCommits(execute, workflow.OutcomeBlocked, listed); got != ErrBlockedWithCommits {
		t.Fatalf("blocked with commits = %q", got)
	}
	if got := blockedWithCommits(execute, workflow.OutcomeDone, listed); got != "" {
		t.Fatalf("done with commits = %q", got)
	}
	if got := blockedWithCommits(execute, workflow.OutcomeBlocked, "## Changes\nStuck.\n"); got != "" {
		t.Fatalf("blocked without commits = %q", got)
	}
}
