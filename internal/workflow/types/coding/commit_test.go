package coding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	gogit "github.com/go-git/go-git/v5"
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
	write := func(name, text string) {
		path := filepath.Join(cwd, filepath.FromSlash(name))
		must.OK(t, os.MkdirAll(filepath.Dir(path), 0o755))
		must.OK(t, os.WriteFile(path, []byte(text), 0o600))
	}
	testkit.GitInitEmpty(t, cwd)
	write("README", "x\n")
	testkit.GitCommitAll(t, cwd, "feat: start")
	testkit.GitCommitAll(t, cwd, "fix(core): keep going")
	write("mine.txt", "the user's own work\n")
	host := testkit.NewFakePorts(agent, cwd)
	env := append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	runner := execrun.Runner{Env: env}
	e := New(host, runner, nil, Config{AgentDir: agent, Env: env})
	closeAtCleanup(t, e)
	id, _, err := e.store.CreateRun(workflow.CreateRunOpts{Cwd: cwd, Task: "add a cache"})
	must.OK(t, err)
	must.OK(t, e.store.SaveState(id, workflow.State{Stage: workflow.StageExecute, SessionID: host.SessionID()}))
	marker := spec.Marker{ID: id, Stage: workflow.StageExecute}
	raw, err := json.Marshal(marker)
	must.OK(t, err)
	host.AppendEntry(workflow.MarkerType, json.RawMessage(raw))
	must.OK(t, e.recordBaseline(t.Context(), id))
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
	must.Contain(t, problem("## Commits\n- Add a cache | cache/cache.go, cache/cache_test.go, docs/cache.md\n"), "type and a colon")
	must.Contain(t, problem("## Commits\n- feat(cache): add a cache, generated with Claude | cache/cache.go, cache/cache_test.go, docs/cache.md\n"), "names no model")
	must.Contain(t, problem("## Commits\n- feat(cache): add a cache | cache/cache.go, cache/cache_test.go\n"), "docs/cache.md")
	must.Contain(t, problem("## Commits\n- feat(cache): add a cache | cache/cache.go, mine.txt, cache/cache_test.go, docs/cache.md\n"), "mine.txt")
	handoff := "## Changes\nx\n\n## Commits\n- feat(cache): add a cache | cache/cache.go, cache/cache_test.go\n- docs: describe the cache | docs/cache.md\n"
	if got := problem(handoff); got != "" {
		t.Fatal(got)
	}
	must.OK(t, e.store.WriteFile(e.store.ArtifactPath(marker.ID, workflow.StageExecute), []byte(handoff), 0o600))
	e.commitRun(ctx, marker)
	log := lastCommits(t, e.host.Cwd(), 2)
	if want := []string{"docs: describe the cache", "docs/cache.md", "feat(cache): add a cache", "cache/cache.go", "cache/cache_test.go"}; !slices.Equal(log, want) {
		t.Fatalf("log = %q, want %q", log, want)
	}
	if status := uncommitted(t, e.host.Cwd()); status != "?? mine.txt" {
		t.Fatalf("left %q, want only the user's file", status)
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

func TestADoneRunCommitsWhatADirectoryEntryCovers(t *testing.T) {
	e, marker, write := inRepository(t)
	write("cache/cache.go", "package cache\n")
	write("cache/cache_test.go", "package cache\n")
	ctx := t.Context()
	handoff := "## Changes\nx\n\n## Commits\n- feat(cache): add a cache | cache/\n"
	if problem, _ := e.commitProblem(ctx, marker, workflow.OutcomeDone, handoff); problem != "" {
		t.Fatal(problem)
	}
	must.OK(t, e.store.WriteFile(e.store.ArtifactPath(marker.ID, workflow.StageExecute), []byte(handoff), 0o600))
	e.commitRun(ctx, marker)
	if log := lastCommits(t, e.host.Cwd(), 1); !slices.Equal(log, []string{"feat(cache): add a cache", "cache/cache.go", "cache/cache_test.go"}) {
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
	must.OK(t, err)
	if err := e.beginRun(ctx, fresh); err != nil || e.touched(fresh) == nil {
		t.Fatalf("a new run begins its touched note: %v", err)
	}
	pass := e.watchPass(ctx, fresh)
	write("cache/cache.go", "package cache\n")
	pass.Done(ctx)
	write("other.md", "another agent's work\n")
	pass = e.watchPass(ctx, fresh)
	write("cache/cache_test.go", "package cache\n")
	pass.Done(ctx)
	files, err := e.ownFiles(ctx, fresh)
	must.OK(t, err)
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
	must.OK(t, err)
	must.OK(t, e.beginRun(ctx, run))
	pass := e.watchPass(ctx, run)
	write("cache/cache.go", "package cache\n")
	write("sgl", "\x7fELF\x02\x01\x01")
	changed := pass.Done(ctx)
	if left := e.builtLeft(ctx, changed); !strings.Contains(left, ": sgl.") || strings.Contains(left, "cache.go") {
		t.Fatalf("told %q of %v", left, changed)
	}
	marker.ID = run
	if problem, _ := e.commitProblem(ctx, marker, workflow.OutcomeDone, "## Commits\n- feat(cache): add a cache | cache/\n"); problem != "" {
		t.Fatalf("the handoff has to place the program: %s", problem)
	}
	if _, err := testkit.GitWorktree(t, e.host.Cwd()).Add("sgl"); err != nil {
		t.Fatal(err)
	}
	must.Equal(t, e.builtLeft(ctx, changed), "")
}

func uncommitted(t *testing.T, dir string) string {
	t.Helper()
	status, err := testkit.GitWorktree(t, dir).Status()
	must.OK(t, err)
	return strings.TrimSpace(status.String())
}

func lastCommits(t *testing.T, dir string, count int) []string {
	t.Helper()
	log, err := testkit.GitOpen(t, dir).Log(&gogit.LogOptions{})
	must.OK(t, err)
	var lines []string
	for range count {
		c, err := log.Next()
		must.OK(t, err)
		subject, _, _ := strings.Cut(c.Message, "\n")
		lines = append(lines, subject)
		stats, err := c.Stats()
		must.OK(t, err)
		for _, file := range stats {
			lines = append(lines, file.Name)
		}
	}
	return lines
}

func TestARecoveryPassCannotEndARunWithUncommittedChanges(t *testing.T) {
	e, marker, write := inRepository(t)
	ctx := t.Context()
	research := spec.Marker{ID: marker.ID, Stage: workflow.StageResearch}
	recovering := workflow.State{Stage: workflow.StageResearch, Recoveries: 1}
	must.Equal(t, e.unfinishedRecovery(ctx, research, recovering, workflow.OutcomeDone), "")
	write("cache/cache.go", "package cache\n")
	must.Contain(t, e.unfinishedRecovery(ctx, research, recovering, workflow.OutcomeDone), "1 changed files")
	must.Equal(t, e.unfinishedRecovery(ctx, research, recovering, workflow.OutcomeAdvance), "")
	must.Equal(t, e.unfinishedRecovery(ctx, research, workflow.State{Stage: workflow.StageResearch}, workflow.OutcomeDone), "")
}

func TestABlockedExecuteCannotListCommits(t *testing.T) {
	execute := spec.Marker{ID: "run-x", Stage: workflow.StageExecute}
	listed := "## Changes\nAll steps done.\n\n## Commits\n- refactor: nest packages | internal/\n"
	must.Equal(t, blockedWithCommits(execute, workflow.OutcomeBlocked, listed), ErrBlockedWithCommits)
	must.Equal(t, blockedWithCommits(execute, workflow.OutcomeDone, listed), "")
	must.Equal(t, blockedWithCommits(execute, workflow.OutcomeBlocked, "## Changes\nStuck.\n"), "")
}
