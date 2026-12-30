package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// A replay is a commit someone made once, to be made again from the commit
// before it. The tests that came with it are hidden and decide the score.
type replay struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
	// Prompt is the task; empty takes the commit's message, which seldom says
	// what names the tests use.
	Prompt string `json:"prompt"`
	// Test runs the hidden tests; empty is go test of their packages.
	Test []string `json:"test"`
}

var (
	errNoHiddenTests = errors.New("the commit changes no tests")
	errProvesNothing = errors.New("the hidden tests pass without the change")
	errBrokenCommit  = errors.New("the hidden tests fail on the commit itself")
)

const (
	replayHistory = 50
	replayTimeout = 10 * time.Minute
)

// replayed is a replay ready to run: dir holds the project as it was, with no
// way to reach the commit.
type replayed struct {
	name   string
	dir    string
	prompt string
	hidden map[string]string
	gone   []string
	test   []string
	env    []string
}

func isReplayTest(name string) bool {
	base := path.Base(name)
	for _, part := range strings.Split(path.Dir(name), "/") {
		if slices.Contains([]string{"testdata", "tests", "test", "__tests__"}, part) {
			return true
		}
	}
	return isTestFile(name) || strings.HasSuffix(base, "_test.py") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.")
}

func gitText(ctx context.Context, dir string, args ...string) (string, error) {
	result, err := process.RunCommand(ctx, dir, append([]string{"git"}, args...), nil, 5*time.Minute, 64<<20)
	if err != nil {
		return "", err
	}
	if result.Code != 0 {
		return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(result.Stderr))
	}
	return result.Stdout, nil
}

func prepareReplay(t *testing.T, r replay) (replayed, error) {
	t.Helper()
	ctx := t.Context()
	out := replayed{prompt: r.Prompt, test: r.Test, hidden: map[string]string{}, env: replayEnv(t)}
	out.dir = filepath.Join(t.TempDir(), "repo")
	source, err := filepath.Abs(r.Repo)
	if err != nil {
		return out, err
	}
	commit, err := gitText(ctx, source, "rev-parse", "--verify", r.Commit+"^{commit}")
	if err != nil {
		return out, err
	}
	r.Commit = strings.TrimSpace(commit)
	out.name = filepath.Base(source) + "@" + r.Commit[:8]
	parent, err := gitText(ctx, source, "rev-parse", r.Commit+"^")
	if err != nil {
		return out, err
	}
	parent = strings.TrimSpace(parent)
	must.OK(t, os.MkdirAll(out.dir, 0o700))
	for _, step := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"fetch", "--quiet", "--no-tags", fmt.Sprintf("--depth=%d", replayHistory), "file://" + source, parent},
		{"reset", "--quiet", "--hard", parent},
		{"config", "user.name", "eval"},
		{"config", "user.email", "eval@example.com"},
	} {
		if _, err := gitText(ctx, out.dir, step...); err != nil {
			return out, err
		}
	}
	if out.prompt == "" {
		if out.prompt, err = gitText(ctx, source, "log", "-1", "--format=%B", r.Commit); err != nil {
			return out, err
		}
	}
	changed, err := gitText(ctx, source, "diff", "--name-status", "--no-renames", "-z", parent, r.Commit)
	if err != nil {
		return out, err
	}
	fields := strings.Split(strings.TrimSuffix(changed, "\x00"), "\x00")
	packages := map[string]bool{}
	for pair := range slices.Chunk(fields, 2) {
		if len(pair) != 2 || !isReplayTest(pair[1]) {
			continue
		}
		if pair[0] == "D" {
			out.gone = append(out.gone, pair[1])
			continue
		}
		body, err := gitText(ctx, source, "show", r.Commit+":"+pair[1])
		if err != nil {
			return out, err
		}
		out.hidden[pair[1]] = body
		if strings.HasSuffix(pair[1], "_test.go") {
			packages["./"+path.Dir(pair[1])] = true
		}
	}
	if len(out.hidden) == 0 || len(out.test) == 0 && len(packages) == 0 {
		return out, errNoHiddenTests
	}
	if len(out.test) == 0 {
		out.test = append([]string{"go", "test", "-count=1"}, slices.Sorted(maps.Keys(packages))...)
	}
	if out.score(t, out.dir) == nil {
		return out, errProvesNothing
	}
	solved := filepath.Join(t.TempDir(), "solved")
	must.OK(t, os.MkdirAll(solved, 0o700))
	for _, step := range [][]string{{"init", "--quiet"}, {"fetch", "--quiet", "--no-tags", "--depth=1", "file://" + source, r.Commit}, {"reset", "--quiet", "--hard", "FETCH_HEAD"}} {
		if _, err := gitText(ctx, solved, step...); err != nil {
			return out, err
		}
	}
	if err := out.score(t, solved); err != nil {
		return out, fmt.Errorf("%w: %w", errBrokenCommit, err)
	}
	return out, nil
}

// score runs the hidden tests on a copy of dir, so that the run's own edits of
// them count for nothing.
func (r replayed) score(t *testing.T, dir string) error {
	t.Helper()
	clean := filepath.Join(t.TempDir(), "score")
	must.OK(t, os.CopyFS(clean, os.DirFS(dir)))
	for _, name := range r.gone {
		if err := os.Remove(filepath.Join(clean, filepath.FromSlash(name))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	writeFiles(t, clean, r.hidden)
	result, err := process.RunCommand(t.Context(), clean, r.test, r.env, replayTimeout, 32<<10)
	switch {
	case err != nil:
		return err
	case result.ContextErr != nil:
		return result.ContextErr
	case result.Code != 0:
		return fmt.Errorf("%s exited with %d\n%s%s", r.test[0], result.Code, result.Stdout, result.Stderr)
	}
	return nil
}

// replayEnv is a home directory of its own, with the caches of the user's so
// that dependencies are not downloaded again.
func replayEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "GOTOOLCHAIN=local"}
	for _, key := range []string{"PATH", "SystemRoot", "PATHEXT", "COMSPEC", "TMPDIR", "TEMP", "TMP", "GOFLAGS"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	result, err := process.RunCommand(t.Context(), home, []string{"go", "env", "GOCACHE", "GOMODCACHE"}, nil, time.Minute, 4096)
	must.OK(t, err)
	if caches := strings.Fields(result.Stdout); len(caches) == 2 {
		env = append(env, "GOCACHE="+caches[0], "GOMODCACHE="+caches[1])
	}
	return env
}

func readReplays(file string) ([]replay, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out []replay
	return out, json.Unmarshal(data, &out)
}

func clampHistory(t *testing.T) string {
	t.Helper()
	testkit.RequireGit(t)
	offlineGo(t)
	dir := repository(t, limitFiles)
	fixed := strings.TrimSuffix(limitFiles[limitFile], "\n") + "\n\nfunc Percent(v int) int { return Clamp(v, 0, 100) }\n"
	writeFiles(t, dir, map[string]string{limitFile: fixed, "limit/percent_test.go": percentTask.hidden["limit/score_test.go"]})
	testkit.GitCommitAll(t, dir, "Add limit.Percent, which clamps to the range 0 to 100")
	writeFiles(t, dir, map[string]string{"README.md": "limits\n"})
	testkit.GitCommitAll(t, dir, "Document the package")
	writeFiles(t, dir, map[string]string{"limit/more_test.go": "package limit\n\nimport \"testing\"\n\nfunc TestLow(t *testing.T) {\n\tif Clamp(-1, 0, 1) != 0 {\n\t\tt.Fatal()\n\t}\n}\n"})
	testkit.GitCommitAll(t, dir, "Test the lower bound")
	return dir
}

func TestAReplayHidesTheCommitItAsksFor(t *testing.T) {
	r, err := prepareReplay(t, replay{Repo: clampHistory(t), Commit: "HEAD~2"})
	must.OK(t, err)
	if !strings.Contains(r.prompt, "Add limit.Percent") {
		t.Errorf("prompt = %q, want the commit's message", r.prompt)
	}
	if text := readFile(t, r.dir, limitFile); strings.Contains(text, "Percent") {
		t.Errorf("limit.go = %q, want it as it was before the commit", text)
	}
	log, err := gitText(t.Context(), r.dir, "log", "--all", "--format=%s")
	must.OK(t, err)
	if strings.TrimSpace(log) != "init" {
		t.Errorf("history = %q, want nothing of the commit or later ones", log)
	}
	if err := r.score(t, r.dir); err == nil {
		t.Error("the project as it was passes the hidden tests")
	}
}

func TestAReplayNeedsTestsThatOnlyTheCommitPasses(t *testing.T) {
	dir := clampHistory(t)
	for commit, want := range map[string]error{"HEAD~1": errNoHiddenTests, "HEAD": errProvesNothing} {
		if _, err := prepareReplay(t, replay{Repo: dir, Commit: commit}); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", commit, err, want)
		}
	}
}
