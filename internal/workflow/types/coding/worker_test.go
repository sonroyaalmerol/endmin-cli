package coding_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestSourcePath(t *testing.T) {
	allowed := []string{"internal/workflow.go", "a/b/c.ts", "Dockerfile", "Makefile", "go.mod", "dir with space/x.py", "pkg+name/y.rs", "@scope/z.mjs", "x-y/z.vue", "README.md", "a/b/c.swift"}
	for _, path := range allowed {
		if !coding.SourcePath(path) {
			t.Fatalf("SourcePath(%q) = false, want true", path)
		}
	}
	blocked := []string{"", ".git/config", "internal/.git-like/x.go", "../x.go", "a//b.go", "node_modules/x.js", "vendor/y.go", "secrets.json", "secret_key.go", "credentials/x.go", "credential.yaml.go", "private_keys/x.go", "private-key.go", "privatekeys/a.go", "a.txt", "a.tar.gz", "x.go/", "/abs/x.go", "a/b(c).go", "a\\b.go", "a\nb.go", "sp ace/x.go/", ".gitignore", "auth.json"}
	for _, path := range blocked {
		if coding.SourcePath(path) {
			t.Fatalf("SourcePath(%q) = true, want false", path)
		}
	}
	if coding.SourcePath("node_modules.go") {
		t.Fatalf("node_modules.go matches the secret-part pattern")
	}
}

func TestTruncateHead(t *testing.T) {
	if got := coding.TruncateHead("abc", 10); got.Content != "abc" || got.Truncated {
		t.Fatalf("short = %+v", got)
	}
	if got := coding.TruncateHead("", 10); got.Content != "" || got.Truncated {
		t.Fatalf("empty = %+v", got)
	}
	if got := coding.TruncateHead("a\nb\n", 10); got.Content != "a\nb\n" || got.Truncated {
		t.Fatalf("trailing newline kept = %+v", got)
	}
	if got := coding.TruncateHead("a\nb\n", 3); got.Content != "a\nb" || !got.Truncated {
		t.Fatalf("trailing newline dropped = %+v", got)
	}
	if got := coding.TruncateHead("abcdef\ngh", 5); got.Content != "" || !got.Truncated {
		t.Fatalf("first line too long = %+v", got)
	}
	if got := coding.TruncateHead("ab\ncd\nef", 6); got.Content != "ab\ncd" || !got.Truncated {
		t.Fatalf("second line overflows = %+v", got)
	}
	if got := coding.TruncateHead("ab\ncd\nef", 8); got.Content != "ab\ncd\nef" || got.Truncated {
		t.Fatalf("exact fit = %+v", got)
	}
	if got := coding.TruncateHead("ab\ncd\ne\n", 7); got.Content != "ab\ncd\ne" || !got.Truncated {
		t.Fatalf("exact fit without trailing = %+v", got)
	}
	many := strings.Repeat("x\n", 2001)
	if got := coding.TruncateHead(many, 1<<20); got.Content != strings.TrimSuffix(strings.Repeat("x\n", 2000), "\n") || !got.Truncated {
		t.Fatalf("line limit = %+v (%d lines)", got, strings.Count(got.Content, "\n")+1)
	}
}

func TestScoutToolsWithGit(t *testing.T) {
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "internal", "workflow.go"), "package x\n\nfunc F() {}\n")
	write(t, filepath.Join(repo, "README.md"), "# readme\n")
	write(t, filepath.Join(repo, "Dockerfile"), "FROM scratch\n")
	write(t, filepath.Join(repo, "go.mod"), "module x\n")
	write(t, filepath.Join(repo, "secret.txt"), "token\n")
	write(t, filepath.Join(repo, "node_modules", "dep", "index.js"), "x\n")
	write(t, filepath.Join(repo, "internal", ".hidden.go"), "package x\n")
	write(t, filepath.Join(repo, "binary.bin"), "\x00\x01")
	write(t, filepath.Join(repo, "blob.go"), "\x00\x01")
	commitAll(t, repo)
	write(t, filepath.Join(repo, "uncommitted.go"), "package x\n")

	ctx := context.Background()
	files, err := coding.ScoutFiles(ctx, repo, "")
	workerMust(t, err)
	for _, want := range []string{"Dockerfile", "README.md", "go.mod", "internal/workflow.go", "uncommitted.go"} {
		if !slices.Contains(strings.Split(files, "\n"), want) {
			t.Fatalf("scout_files missing %q: %q", want, files)
		}
	}
	for _, banned := range []string{"secret.txt", "node_modules", ".hidden.go", "binary.bin"} {
		if strings.Contains(files, banned) {
			t.Fatalf("scout_files leaked %q: %q", banned, files)
		}
	}
	if files, err = coding.ScoutFiles(ctx, repo, "zzz"); err != nil || files != "No matching source paths." {
		t.Fatalf("scout_files no match = %q (%v)", files, err)
	}
	if files, err = coding.ScoutFiles(ctx, filepath.Join(repo, "internal"), "workflow"); err != nil || files != "workflow.go" {
		t.Fatalf("scout_files from subdir = %q (%v)", files, err)
	}
	if files, err = coding.ScoutFiles(ctx, t.TempDir(), ""); err != nil || files != "No matching source paths." {
		t.Fatalf("scout_files outside git = %q (%v)", files, err)
	}

	matches, err := coding.ScoutSearch(ctx, repo, "func F", "")
	workerMust(t, err)
	if matches != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("scout_search = %q", matches)
	}
	if matches, err = coding.ScoutSearch(ctx, repo, "F", "internal"); err != nil || matches != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("scoped scout_search = %q (%v)", matches, err)
	}
	if matches, err = coding.ScoutSearch(ctx, repo, "readme", "README.md"); err != nil || matches != "README.md:1: # readme" {
		t.Fatalf("file scout_search = %q (%v)", matches, err)
	}
	if matches, err = coding.ScoutSearch(ctx, repo, "nothing-here-xyz", ""); err != nil || matches != "No matching source lines." {
		t.Fatalf("scout_search no match = %q (%v)", matches, err)
	}
	if matches, err = coding.ScoutSearch(ctx, repo, "token", ""); err != nil || matches != "No matching source lines." {
		t.Fatalf("scout_search skips private files = %q (%v)", matches, err)
	}
	if _, err = coding.ScoutSearch(ctx, repo, "x", "../etc"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("scout_search scope = %v", err)
	}
	if _, err = coding.ScoutSearch(ctx, repo, "x", ".git"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("scout_search hidden scope = %v", err)
	}
	if _, err = coding.ScoutSearch(ctx, repo, "x", "a//b"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("scout_search empty part = %v", err)
	}

	excerpt, err := coding.ScoutRead(ctx, repo, "internal/workflow.go", 3, 1)
	workerMust(t, err)
	if excerpt != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("scout_read = %q", excerpt)
	}
	excerpt, err = coding.ScoutRead(ctx, repo, "internal/workflow.go", 0, 0)
	workerMust(t, err)
	if excerpt != "internal/workflow.go:1: package x\ninternal/workflow.go:2: \ninternal/workflow.go:3: func F() {}\ninternal/workflow.go:4: " {
		t.Fatalf("scout_read defaults = %q", excerpt)
	}
	if excerpt, err = coding.ScoutRead(ctx, repo, "internal/workflow.go", 99, 5); err != nil || excerpt != "No lines in that range." {
		t.Fatalf("scout_read out of range = %q (%v)", excerpt, err)
	}
	if _, err = coding.ScoutRead(ctx, repo, ".git/config", 1, 1); err == nil || err.Error() != "Only working-tree-relative source paths are allowed." {
		t.Fatalf("scout_read guard = %v", err)
	}
	if _, err = coding.ScoutRead(ctx, repo, "missing.go", 1, 1); err == nil || err.Error() != "That file is not readable source." {
		t.Fatalf("scout_read missing = %v", err)
	}
	if _, err = coding.ScoutRead(ctx, repo, "blob.go", 1, 1); err == nil || err.Error() != "That file is not readable source." {
		t.Fatalf("scout_read binary = %v", err)
	}
}

func TestReviewDiffWithGit(t *testing.T) {
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "old\n")
	write(t, filepath.Join(repo, "stable.md"), "same\n")
	commitAll(t, repo)
	write(t, filepath.Join(repo, "retry.go"), "new\n")
	write(t, filepath.Join(repo, "untracked.go"), "package u\n")

	runner := coding.ExecRunner{}
	ctx := context.Background()
	cases := []struct {
		paths []string
		err   string
	}{
		{nil, "Scoped review needs one to sixteen explicit repository-relative source paths."},
		{[]string{"../x.go"}, "Scoped review needs one to sixteen explicit repository-relative source paths."},
		{[]string{"retry.go", "secret.txt"}, "Scoped review needs one to sixteen explicit repository-relative source paths."},
	}
	var seventeen []string
	for i := range 17 {
		seventeen = append(seventeen, "f"+string(rune('a'+i))+".go")
	}
	cases = append(cases, struct {
		paths []string
		err   string
	}{seventeen, "Scoped review needs one to sixteen explicit repository-relative source paths."})
	cases = append(cases, struct {
		paths []string
		err   string
	}{[]string{"untracked.go"}, "Scoped review cannot include untracked paths. No review was dispatched."})
	cases = append(cases, struct {
		paths []string
		err   string
	}{[]string{"stable.md"}, "Scoped review needs a nonempty tracked diff below 48 KiB. Narrow the review scope."})
	for _, tc := range cases {
		_, err := coding.ReviewDiff(ctx, runner, repo, tc.paths)
		if err == nil || err.Error() != tc.err {
			t.Fatalf("ReviewDiff(%v) = %v, want %q", tc.paths, err, tc.err)
		}
	}
	diff, err := coding.ReviewDiff(ctx, runner, filepath.Join(repo, "sub"), []string{"retry.go"})
	if err == nil {
		t.Fatalf("ReviewDiff from a missing subdir = %q", diff)
	}
	workerMust(t, os.MkdirAll(filepath.Join(repo, "sub"), 0o700))
	diff, err = coding.ReviewDiff(ctx, runner, filepath.Join(repo, "sub"), []string{"retry.go"})
	workerMust(t, err)
	if !strings.Contains(diff, "+++ b/retry.go") || !strings.Contains(diff, "@@ -1 +1 @@") || !strings.Contains(diff, "-old\n+new") || strings.Contains(diff, "stable.md") {
		t.Fatalf("ReviewDiff = %q", diff)
	}
	if _, err = coding.ReviewDiff(ctx, runner, t.TempDir(), []string{"retry.go"}); err == nil || err.Error() != "Scoped review needs a Git worktree." {
		t.Fatalf("ReviewDiff outside git = %v", err)
	}
}

func (e *workerEnv) client() *llm.Client {
	deps := e.deps(testkit.TestPrefs())
	return llm.NewClient(deps.Config.Models, llm.KeyResolver{Providers: deps.Config.Models.Providers, AgentDir: e.agentDir}, deps.Doer, nil)
}

func TestRunImplementerShellGuardMode(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	marker := filepath.Join(repo, "shell-guard-marker")
	script := func(index int, _ map[string]any) string {
		if index == 0 {
			return testkit.LLMToolCall("call_bash", "bash", `{"command":"python3 -c \"open('shell-guard-marker','w').write('x')\""}`)
		}
		return testkit.LLMSubmit("## Changes\nNone.\n\n## Checks\nnone\n", "done")
	}
	strict := coding.WorkerConfig{Models: spec.ModelConfig{ShellGuard: &spec.ShellGuard{Mode: spec.GateStrict}}}
	e.llmScript = script
	result, err := coding.RunImplementer(context.Background(), e.runner, strict, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo})
	workerMust(t, err)
	if !result.OK {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the strict guard ran the denied command: %v", err)
	}
	e.resetLLM()
	e.llmScript = script
	if _, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the default warn mode did not run the command: %v", err)
	}
}

func TestRunImplementerLoopsInProcess(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	e.llmScript = func(index int, _ map[string]any) string {
		if index == 0 {
			return testkit.LLMToolCall("call_write", "write", `{"path":"a.go","content":"package a\n"}`)
		}
		return testkit.LLMSubmit("## Changes\nWrote a.go.\n\n## Checks\ngo build ./...\n", "done")
	}
	feed := coding.CreateFeed(nil, coding.NewWidgets(), "Implementer x", filepath.Join(t.TempDir(), "implement-1.log"), nil)
	result, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: feed})
	feed.Finish("done")
	workerMust(t, err)
	if !result.OK || result.Edits != 1 || strings.TrimSpace(result.Text) != "## Changes\nWrote a.go.\n\n## Checks\ngo build ./..." || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(repo, "a.go"))
	workerMust(t, err)
	if string(data) != "package a\n" {
		t.Fatalf("a.go = %q", data)
	}
	e.resetLLM()
	if _, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo}); err != nil {
		t.Fatal(err)
	}
	if models := e.llmModels(); len(models) == 0 || slices.ContainsFunc(models, func(model string) bool { return model != "glm-5.4" }) {
		t.Fatalf("implementer models = %q", models)
	}
	e.resetLLM()
	logText, err := os.ReadFile(feed.Path())
	workerMust(t, err)
	if !strings.Contains(string(logText), "→ write {") {
		t.Fatalf("log = %q", logText)
	}

	e.set(func() { e.llmStatus = http.StatusUnauthorized })
	_, err = coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo})
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("auth err = %v, want ErrAuth", err)
	}
	e.set(func() { e.llmStatus = 0 })

	runner := &Runner{}
	runner.Handler = func(Call) (coding.Result, error) {
		return OK(`{"event":"result","result":{"status":"SUCCESS","response":"## Changes\nDone.\n\n## Checks\nnone\n\nOUTCOME: done"}}`), nil
	}
	agy, err := coding.RunImplementer(context.Background(), runner, coding.WorkerConfig{}, nil, coding.ImplementInput{Key: "antigravity/gemini-4-carbon-medium", Prompt: "prompt", Cwd: repo})
	workerMust(t, err)
	if !agy.OK || agy.Text != "## Changes\nDone.\n\n## Checks\nnone" {
		t.Fatalf("agy result = %+v", agy)
	}
	call, _ := runner.Last()
	want := []string{"--model", "gemini-4-carbon-medium", "--dangerously-skip-permissions", "--output-format", "stream-json", "--print-timeout", "2400s", "--print"}
	if !slices.Equal(call.Args[:len(want)], want) || !strings.Contains(call.Args[len(call.Args)-1], "OUTCOME:") {
		t.Fatalf("agy argv = %q", call.Args)
	}

	runner.Reset()
	runner.Handler = func(Call) (coding.Result, error) {
		return OK(`{"event":"result","result":{"status":"SUCCESS","response":"no headings at all"}}`), nil
	}
	_, err = coding.RunImplementer(context.Background(), runner, coding.WorkerConfig{}, nil, coding.ImplementInput{Key: "antigravity/gemini-4-carbon-medium", Prompt: "prompt", Cwd: repo})
	if !errors.Is(err, spec.ErrInvalidOutput) {
		t.Fatalf("invalid handoff err = %v, want ErrInvalidOutput", err)
	}
	if count := countNamedCalls(runner.Calls(), "agy"); count != 3 {
		t.Fatalf("agy calls = %d, want one attempt and two repairs", count)
	}

	runner.Handler = func(Call) (coding.Result, error) {
		return coding.Result{Code: 1, Stderr: "some " + strings.Repeat("e", 2000)}, nil
	}
	result, err = coding.RunImplementer(context.Background(), runner, coding.WorkerConfig{}, nil, coding.ImplementInput{Key: "antigravity/gemini-4-carbon-medium", Prompt: "prompt", Cwd: repo})
	workerMust(t, err)
	if result.OK || len([]rune(result.Error)) != 1500 || !strings.HasSuffix(result.Error, "eeee") {
		t.Fatalf("stderr tail = %q", result.Error)
	}
}

func countNamedCalls(calls []Call, name string) int {
	count := 0
	for _, call := range calls {
		if call.Name == name {
			count++
		}
	}
	return count
}

func TestImplementWorker(t *testing.T) {
	e := workerNewEnv(t)
	store := workflow.New(e.agentDir, coding.Contracts())
	ctx := context.Background()
	run := store.RunDir("run-impl1")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	writeRun(t, store, filepath.Join(run, "03_plan", "output", "plan.md"), "1. edit retry.go\n")

	_, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "do it"}, nil)
	expectResultError(t, coding.ToolResult{}, err, "implement_worker runs only inside the Execute stage of a workflow.")
	e.fake.SetCwd(t.TempDir())
	_, err = e.impl.Execute(ctx, coding.ImplementParams{Prompt: "do it", RunID: "run-impl1"}, nil)
	expectResultError(t, coding.ToolResult{}, err, "This run belongs to a different working directory.")
	e.fake.SetCwd(e.repo)

	e.set(func() {
		e.agyResponse = "## Changes\nDone.\n\n## Checks\nnone\n\nOUTCOME: done"
	})
	e.runner.Handler = func(call Call) (coding.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return OK(" M retry.go\n"), nil
		}
		return e.exec(call)
	}
	e.runner.Reset()
	done, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "Only step 1", RunID: "run-impl1"}, nil)
	workerMust(t, err)
	if done.IsError || done.Details["model"] != "antigravity/gemini-4-carbon-medium" || done.Details["edits"] != 0 {
		t.Fatalf("done = %+v", done)
	}
	artifact := filepath.Join(run, "04_execute", "output", "implement.md")
	if !strings.HasPrefix(done.Text, "Implementation by antigravity/gemini-4-carbon-medium (0 edits). Report: "+artifact) {
		t.Fatalf("done text = %q", done.Text)
	}
	if !strings.Contains(done.Text, "## Changes\nDone.\n\n## Checks\nnone") || !strings.HasSuffix(done.Text, "\n\nWorking tree:\nM retry.go\n\nVerify before finishing: inspect the diff and run the plan's checks."+coding.ImplementNextHint) {
		t.Fatalf("done text = %q", done.Text)
	}
	content, err := store.ReadFile(artifact)
	workerMust(t, err)
	if !strings.Contains(string(content), "## Changes\nDone.\n\n## Checks\nnone") {
		t.Fatalf("artifact = %q", content)
	}
	if !store.HasWorkerReceipt(e.fake, "run-impl1", "implement") {
		t.Fatalf("implement receipt missing")
	}
	last, _ := e.runner.Last()
	if !slices.Equal(last.Args, []string{"status", "--short"}) || last.Opts.Timeout != 5*time.Second || last.Opts.MaxBuffer != 64*1024 || last.Opts.Cwd != e.repo {
		t.Fatalf("status call = %+v", last)
	}
	if names := e.runner.Names(); !slices.Equal(names, []string{"agy", "git"}) {
		t.Fatalf("commands = %v", names)
	}
	agyCall := e.runner.Calls()[0]
	if !slices.Equal(agyCall.Args[:7], []string{"--model", "gemini-4-carbon-medium", "--dangerously-skip-permissions", "--output-format", "stream-json", "--print-timeout", "2400s"}) || !strings.Contains(agyCall.Args[len(agyCall.Args)-1], "OUTCOME:") {
		t.Fatalf("agy argv = %q", agyCall.Args)
	}
}

func prepareImplementRun(e *workerEnv, id string) string {
	e.t.Helper()
	store := workflow.New(e.agentDir, coding.Contracts())
	run := store.RunDir(id)
	writeRun(e.t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(e.t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	return run
}

func TestImplementWorkerFailsOverInChainOrder(t *testing.T) {
	e := workerNewEnv(t)
	prepareImplementRun(e, "run-skip1")
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	e.impl = coding.NewImplementWorker(e.deps(cfg))
	ctx := context.Background()
	e.set(func() { e.llmStatus = http.StatusUnauthorized })
	result, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "retry", RunID: "run-skip1"}, nil)
	workerMust(t, err)
	notes, _ := result.Details["notes"].([]string)
	if !result.IsError || result.Details["model"] != "ollama-cloud/kimi-k2.7-code" || len(notes) != 2 || !strings.HasPrefix(notes[0], "zai/glm-5.4: authentication failed") || !strings.HasPrefix(notes[1], "ollama-cloud/kimi-k2.7-code: authentication failed") {
		t.Fatalf("auth result = %+v notes = %v", result, notes)
	}

	blocked, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "retry", RunID: "run-skip1"}, nil)
	workerMust(t, err)
	if !blocked.IsError || !strings.HasPrefix(blocked.Text, "No implementation model is available right now (zai/glm-5.4: authentication failed; ollama-cloud/kimi-k2.7-code: authentication failed).") {
		t.Fatalf("blocked = %+v", blocked)
	}

	e.impl.ClearSkipped()
	e.set(func() { e.llmStatus = 0 })
	done, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "retry", RunID: "run-skip1"}, nil)
	workerMust(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("cleared result = %+v", done)
	}
}

func TestWorkerInventoryExcludesProviders(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = append(slices.Clone(cfg.Roles[spec.Scout]), "cloudflare-workers-ai/@cf/cloudflare/clef-flash")
	cfg.Providers = map[string]spec.Provider{"cloudflare-workers-ai": {Tools: spec.BoolPtr(true)}}
	cfg.ExcludeProviders = []string{"cloudflare-workers-ai", spec.DriverProvider}
	inv := coding.Inventory(e.deps(cfg), context.Background())
	for _, key := range inv.WorkerKeys() {
		if strings.HasPrefix(key, "cloudflare-workers-ai/") {
			t.Fatalf("excluded worker model listed: %q", key)
		}
	}
	if len(inv.AgyKeys()) != 0 || !slices.Contains(inv.WorkerKeys(), "zai/glm-5.4") {
		t.Fatalf("inventory worker = %q, agy = %q", inv.WorkerKeys(), inv.AgyKeys())
	}
}

func TestWorkerModelsSkipConfiguredGlobs(t *testing.T) {
	t.Setenv("TEST_WORKER_MODELS_KEY", "key")
	cfg := spec.ModelConfig{
		Roles: map[spec.Role][]string{spec.Scout: {"zai/*", "*/*", "zai/glm-5.4"}},
		Providers: map[string]spec.Provider{
			"zai": {BaseURL: "http://127.0.0.1:1", APIKeyEnv: "TEST_WORKER_MODELS_KEY", Tools: spec.BoolPtr(true)},
		},
	}
	models, err := coding.WorkerModels(context.Background(), cfg, t.TempDir(), nil)
	workerMust(t, err)
	if want := []spec.Model{{Provider: "zai", ID: "glm-5.4"}}; !reflect.DeepEqual(models, want) {
		t.Fatalf("models = %+v, want %+v", models, want)
	}
}

func TestImplementWorkerMissingFiles(t *testing.T) {
	e := workerNewEnv(t)
	ctx := context.Background()
	_, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "x", RunID: "run-none1"}, nil)
	expectResultError(t, coding.ToolResult{}, err, "file does not exist")
	store := workflow.New(e.agentDir, coding.Contracts())
	writeRun(t, store, filepath.Join(store.RunDir("run-none1"), "cwd.txt"), e.repo)
	_, err = e.impl.Execute(ctx, coding.ImplementParams{Prompt: "x", RunID: "run-none1"}, nil)
	expectResultError(t, coding.ToolResult{}, err, "file does not exist")
}

func TestBrowseLogsEmpty(t *testing.T) {
	e := workerNewEnv(t)
	workerMust(t, e.discover.BrowseLogs(context.Background()))
	if len(e.fake.Notifies) != 1 || e.fake.Notifies[0] != (testkit.NotifyCall{Level: "info", Message: "No worker activity logs yet."}) {
		t.Fatalf("notifies = %+v", e.fake.Notifies)
	}
	if len(e.fake.Editors) != 0 || len(e.promptLabels()) != 0 {
		t.Fatalf("no picker or editor expected")
	}
}

func TestExecRunnerEnv(t *testing.T) {
	runner := coding.ExecRunner{Env: []string{"ENDMIN_TEST_VALUE=from-env"}}
	result, err := runner.Run(context.Background(), "sh", []string{"-c", "printf %s \"$ENDMIN_TEST_VALUE\""}, coding.RunOpts{}, nil)
	workerMust(t, err)
	if result.Stdout != "from-env" || result.Code != 0 {
		t.Fatalf("result = %+v", result)
	}
	override, err := runner.Run(context.Background(), "sh", []string{"-c", `printf %s "$X"`}, coding.RunOpts{Env: []string{"X=y"}}, nil)
	workerMust(t, err)
	if override.Code != 0 || override.Stdout != "y" {
		t.Fatalf("per-run env = %+v", override)
	}
	inherited, err := coding.ExecRunner{}.Run(context.Background(), "sh", []string{"-c", "test -n \"$HOME\""}, coding.RunOpts{}, nil)
	workerMust(t, err)
	if inherited.Code != 0 {
		t.Fatalf("inherited env = %+v", inherited)
	}
	if label := coding.LogLabel("/agent/workflows/endmin/runs/run-abc123/04_execute/output/review-1.log", []byte("# Reviewer x\n# started\n"), time.Date(2026, 12, 6, 15, 4, 5, 0, time.UTC)); label != "3:04:05 PM ● running Reviewer x — run-abc123/04_execute/output/review-1.log" {
		t.Fatalf("label = %q", label)
	}
	if label := coding.LogLabel("/agent/workflows/endmin/logs/x-scout.log", []byte("# Scout y\n# finished\n"), time.Time{}); label != "12:00:00 AM Scout y — x-scout.log" {
		t.Fatalf("label = %q", label)
	}
}

func TestReviewChangesLoopCap(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	ctx := context.Background()
	e.set(func() {
		e.failedReview = true
		e.llmMarkdown = "## Verdict\nchanges\n\n## Findings\nfix the retry.\n"
		e.llmOutcome = "changes"
	})
	for attempt := range 3 {
		result, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
		workerMust(t, err)
		if result.IsError {
			t.Fatalf("review %d = %+v", attempt, result)
		}
		if strings.Contains(result.Text, coding.ReviewLoopStopText) != (attempt == 2) {
			t.Fatalf("review %d text = %q", attempt, result.Text)
		}
	}

	e.set(func() {
		e.llmMarkdown = ""
		e.llmOutcome = ""
	})
	prepareImplementRun(e, runID)
	blocked, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "another pass", RunID: runID}, nil)
	workerMust(t, err)
	if !blocked.IsError || blocked.Text != coding.ReviewLoopStopText {
		t.Fatalf("a third change round must stop the implementer: %+v", blocked)
	}
}

func TestImplementWorkerMaxTurnsAdvice(t *testing.T) {
	e := workerNewEnv(t)
	e.repo = workerInitRepo(t)
	e.fake.SetCwd(e.repo)
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	commitAll(t, e.repo)
	prepareImplementRun(e, runID)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	e.impl = coding.NewImplementWorker(e.deps(cfg))
	e.llmScript = func(int, map[string]any) string {
		return testkit.LLMToolCall("call_read", "read_file", `{"path":"retry.go"}`)
	}
	result, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Fix retry", RunID: runID}, nil)
	workerMust(t, err)
	want := fmt.Sprintf(coding.MaxTurnsAdviceFmt, llm.DefaultMaxTurns)
	if !result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want error %q", result, want)
	}
}

func TestWorkersNeverExecPi(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "package retry\n")
	commitAll(t, repo)
	e.runner.Handler = func(call Call) (coding.Result, error) {
		if call.Name == workerForbiddenBinary {
			t.Fatalf("a worker executed a subprocess model binary: %+v", call)
		}
		return e.exec(call)
	}
	if _, _, err := coding.RunScout(context.Background(), e.runner, coding.WorkerConfig{}, coding.ScoutParams{
		Client: e.client(),
		Model:  spec.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   "task",
		Cwd:    repo,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo}); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverWorkerMaxTurnsAdvice(t *testing.T) {
	e := workerNewEnv(t)
	e.repo = workerInitRepo(t)
	e.fake.SetCwd(e.repo)
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	commitAll(t, e.repo)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = []string{"zai/glm-5.3-flash"}
	e.discover = coding.NewDiscoverWorker(e.deps(cfg))
	e.llmScript = func(int, map[string]any) string {
		return testkit.LLMToolCall("call_read", "scout_read", `{"path":"retry.go","line":1,"limit":5}`)
	}
	scout, err := e.discover.Execute(context.Background(), coding.DiscoverParams{Prompt: "Map the retry code"}, nil)
	workerMust(t, err)
	if !scout.IsError || !strings.Contains(scout.Text, "narrower follow-up") {
		t.Fatalf("scout = %+v", scout)
	}
}

func TestDiscoverWorkerFailsOverOnQuotaText(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Reviewer] = []string{"antigravity/gemini-4-hydrogen-low", "zai/glm-5.4"}
	e.discover = coding.NewDiscoverWorker(e.deps(cfg))
	e.set(func() { e.failedReview = true })

	review, err := e.discover.Execute(context.Background(), reviewParams("retry.go"), nil)
	workerMust(t, err)
	if review.IsError || review.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("review = %+v", review)
	}
	notes, _ := review.Details["notes"].([]string)
	if !slices.Equal(notes, []string{"antigravity/gemini-4-hydrogen-low: quota exhausted"}) {
		t.Fatalf("notes = %q", notes)
	}
}

func TestDiscoverWorkerStopsOnUnclassifiedFailure(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = []string{"zai/glm-5.3-flash", "ollama-cloud/mimo-v2.6-flash"}
	e.discover = coding.NewDiscoverWorker(e.deps(cfg))
	e.set(func() { e.llmStatus = http.StatusTeapot })

	stopped, err := e.discover.Execute(context.Background(), coding.DiscoverParams{Prompt: "Map the retry code"}, nil)
	workerMust(t, err)
	if !stopped.IsError || !strings.Contains(stopped.Text, "refused") {
		t.Fatalf("stopped = %+v", stopped)
	}
	if models := e.llmModels(); len(models) != 1 {
		t.Fatalf("models = %q, want only the first model tried", models)
	}
}

func TestDiscoverWorkerExhaustedChain(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = []string{"nowhere/one", "nowhere/two"}
	e.discover = coding.NewDiscoverWorker(e.deps(cfg))

	blocked, err := e.discover.Execute(context.Background(), coding.DiscoverParams{Prompt: "Map the retry code"}, nil)
	workerMust(t, err)
	if !blocked.IsError || !strings.HasPrefix(blocked.Text, "No scout model is available right now (nowhere/one: ") {
		t.Fatalf("blocked = %+v", blocked)
	}
	notes, _ := blocked.Details["notes"].([]string)
	if len(notes) != 2 {
		t.Fatalf("notes = %q", notes)
	}
	if models := e.llmModels(); len(models) != 0 {
		t.Fatalf("models = %q, want no request", models)
	}
	_, err = e.discover.Execute(context.Background(), coding.DiscoverParams{Prompt: "Map again"}, nil)
	if err == nil || !strings.Contains(err.Error(), "Wait for the user") {
		t.Fatalf("second call err = %v, want the wait note", err)
	}
}

func implementStatusHandler(e *workerEnv) {
	e.runner.Handler = func(call Call) (coding.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return OK(""), nil
		}
		return e.exec(call)
	}
}

func TestImplementWorkerStopsOnUnclassifiedFailure(t *testing.T) {
	e := workerNewEnv(t)
	prepareImplementRun(e, "run-stop1")
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	e.impl = coding.NewImplementWorker(e.deps(cfg))
	implementStatusHandler(e)
	e.set(func() { e.llmStatus = http.StatusTeapot })

	_, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Step 1", RunID: "run-stop1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %v", err)
	}
	if models := e.llmModels(); len(models) != 1 {
		t.Fatalf("models = %v, want only the first model tried", models)
	}
}

func TestImplementWorkerFailsOverOnQuotaText(t *testing.T) {
	e := workerNewEnv(t)
	prepareImplementRun(e, "run-quota1")
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4"}
	e.impl = coding.NewImplementWorker(e.deps(cfg))
	implementStatusHandler(e)
	e.set(func() { e.agyFailure = &coding.Result{Code: 1, Stderr: "429 rate limit exceeded"} })

	done, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Step 1", RunID: "run-quota1"}, nil)
	workerMust(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v", done)
	}
	notes, _ := done.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "antigravity/gemini-4-carbon-medium: rate limited") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestImplementWorkerWalkIsExhausted(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	impl := coding.NewImplementWorker(e.deps(cfg))
	tried := 0
	var notes []string
	_, err := coding.WalkImplementer(impl, context.Background(), llm.NewFailoverLedger(nil), &notes, func(string) error {
		tried++
		return llm.FailoverWith(llm.FailoverProvider, errors.New("boom"))
	})
	var exhausted *llm.FailoverExhaustedError
	if !errors.As(err, &exhausted) || exhausted.Slot != "implementer" || len(exhausted.Attempts) != 2 || tried != 2 {
		t.Fatalf("err = %v tried = %d notes = %q", err, tried, notes)
	}
}

// backendRunner adapts the worker's test runner to the narrow command runner
// the backend registry asks for, so agy discovery and worker execution stay
// deterministic without an agy binary on the machine.
type backendRunner struct{ runner coding.Runner }

func (r backendRunner) Run(ctx context.Context, name string, args []string, cwd string, stdin string) (string, string, error) {
	result, err := r.runner.Run(ctx, name, args, coding.RunOpts{Cwd: cwd, Timeout: time.Minute, MaxBuffer: 1 << 20}, nil)
	return result.Stdout, result.Stderr, err
}

// noAntigravityDeps wires the run registry with a policy that refuses every
// antigravity provider, the way core.WithoutAntigravity() does for a real run.
func noAntigravityDeps(e *workerEnv, models spec.ModelConfig) coding.Deps {
	deps := e.deps(models)
	deps.Registry = agent.NewBackendRegistry(agent.BackendDeps{
		Config: deps.Config.Models,
		Policy: agent.BackendPolicy{DisableAntigravity: true},
		Runner: backendRunner{runner: e.runner},
	})
	return deps
}

func TestNoAntigravityRoutesToTheUserProvider(t *testing.T) {
	e := workerNewEnv(t)
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Reviewer: {"antigravity/gemini-x", "zai/glm-5.3-flash"},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	discover := coding.NewDiscoverWorker(noAntigravityDeps(e, cfg))
	e.runner.Reset()
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	result, err := discover.Execute(context.Background(), coding.DiscoverParams{
		Prompt:      "Review the change",
		ReviewPaths: []string{"retry.go"},
	}, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := result.Details["model"]; got != "zai/glm-5.3-flash" {
		t.Fatalf("selected model = %v, want the user provider", got)
	}
	if names := e.runner.Names(); slices.Contains(names, "agy") {
		t.Fatalf("agy ran with antigravity disabled: %v", names)
	}
}

func TestNoAntigravityRefusesTheAgyImplementer(t *testing.T) {
	e := workerNewEnv(t)
	e.runner.Reset()
	_, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{
		Registry: agent.NewBackendRegistry(agent.BackendDeps{
			Policy: agent.BackendPolicy{DisableAntigravity: true},
			Runner: backendRunner{runner: e.runner},
		}),
	}, nil, coding.ImplementInput{
		Key:    "antigravity/gemini-x",
		Prompt: "prompt",
		Cwd:    e.repo,
	})
	if !errors.Is(err, spec.ErrAntigravityDisabled) {
		t.Fatalf("RunImplementer error = %v, want antigravity disabled", err)
	}
	if calls := e.runner.Calls(); len(calls) != 0 {
		t.Fatalf("runner calls = %+v, want none", calls)
	}
}

type fakeClassifier struct {
	mu      sync.Mutex
	verdict spec.Verdict
	reason  string
	calls   int
	tasks   []string
	outputs []spec.StageOutput
}

func (f *fakeClassifier) Judge(_ context.Context, task string, o spec.StageOutput) (spec.Verdict, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.tasks = append(f.tasks, task)
	f.outputs = append(f.outputs, o)
	return f.verdict, f.reason, nil
}

func (f *fakeClassifier) set(verdict spec.Verdict, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verdict = verdict
	f.reason = reason
}

func (f *fakeClassifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type eventSink struct {
	mu     sync.Mutex
	events []coding.VerdictData
	kinds  []string
}

func (s *eventSink) record(kind string, data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds = append(s.kinds, kind)
	if verdict, ok := data.(coding.VerdictData); ok {
		s.events = append(s.events, verdict)
	}
}

func (s *eventSink) verdicts() []coding.VerdictData {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]coding.VerdictData(nil), s.events...)
}

func (e *env) classifyWith(classifier coding.ScopeJudge, sink *eventSink) {
	e.t.Helper()
	cfg := coding.Config{AgentDir: e.agentDir, Models: e.withLLM(testkit.TestPrefs()), Scope: classifier}
	if sink != nil {
		cfg.Events = sink.record
	}
	e.engine = coding.New(e.fake, e.runner, llm.DefaultDoer(), cfg)
}

func TestVerdictReviseReopensTheStageWithTheReason(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: spec.VerdictRevise, reason: "cite the failing tests"}
	sink := &eventSink{}
	e.classifyWith(classifier, sink)
	id := e.startResearch(startPrompt)
	for round := 1; round <= spec.ReviseCap; round++ {
		e.advanceWithReceipt("advance")
		e.nextAuto()
		st := e.readState(id)
		if st.Stage != workflow.StageResearch || st.Outcome != "" || st.Revises != round {
			t.Fatalf("round %d: state = %+v, want the stage re-opened with %d revisions", round, st, round)
		}
		want := fmt.Sprintf(workflow.ReviseHeadFmt, workflow.Stages[workflow.StageResearch].Label, classifier.reason)
		if last := e.lastMessage(); !strings.HasPrefix(last.Text, want) || !strings.Contains(last.Text, e.repairMessage()) {
			t.Fatalf("round %d: revision message = %q, want %q plus the repair text", round, last.Text, want)
		}
		if got := e.readFile(e.store.RunDir(id) + "/overrides.md"); !strings.Contains(got, fmt.Sprintf(workflow.ReviseNoteFmt, "Research", classifier.reason)) {
			t.Fatalf("round %d: overrides.md = %q", round, got)
		}
	}
	e.advanceWithReceipt("advance")
	e.nextAuto()
	if st := e.readState(id); st.Stage != workflow.StageDesign {
		t.Fatalf("after %d revisions the outcome route must advance: %+v", spec.ReviseCap, st)
	}
	if classifier.count() != spec.ReviseCap+1 {
		t.Fatalf("judge calls = %d, want %d", classifier.count(), spec.ReviseCap+1)
	}
	verdicts := sink.verdicts()
	if len(verdicts) != spec.ReviseCap+1 {
		t.Fatalf("verdict events = %+v", verdicts)
	}
	for i, verdict := range verdicts {
		if verdict.Stage != "research" || verdict.Verdict != string(spec.VerdictRevise) || verdict.Reason != classifier.reason {
			t.Fatalf("verdict event %d = %+v", i, verdict)
		}
	}
	if out := classifier.outputs[0]; out.Stage != spec.StageResearch || out.Outcome != spec.OutcomeAdvance || !strings.Contains(out.Markdown, "# Handoff research") {
		t.Fatalf("judge saw %+v, want the accepted research output", out)
	}
	if !strings.Contains(classifier.tasks[0], startPrompt) {
		t.Fatalf("judge task = %q, want the run task", classifier.tasks[0])
	}
}

func TestVerdictRecoverReturnsToResearch(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: spec.VerdictAccept, reason: "fits"}
	e.classifyWith(classifier, nil)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageDesign)
	classifier.set(spec.VerdictRecover, "the audit premise is wrong")
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.expectNotify("info", "Design was blocked. Starting recovery pass 1 in Research.")
	st := e.readState(id)
	if st.Stage != workflow.StageResearch || st.Recoveries != 1 || st.Outcome != "" {
		t.Fatalf("state after recovery = %+v", st)
	}
}

func TestVerdictHaltStopsTheWorkflow(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: spec.VerdictHalt, reason: "the task contradicts itself"}
	sink := &eventSink{}
	e.classifyWith(classifier, sink)
	id := e.startResearch(startPrompt)
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyVerdictHaltFmt, classifier.reason))
	e.expectStatus("Endmin " + id + ": complete")
	st := e.readState(id)
	if !st.Completed || st.Escalated {
		t.Fatalf("state after halt = %+v", st)
	}
	verdicts := sink.verdicts()
	if len(verdicts) != 1 || verdicts[0].Verdict != string(spec.VerdictHalt) || verdicts[0].Reason != classifier.reason {
		t.Fatalf("verdict events = %+v", verdicts)
	}
}

func TestBlockedOutcomeSkipsTheJudge(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: spec.VerdictHalt, reason: "must not be consulted"}
	e.classifyWith(classifier, nil)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	e.handoff("# Blocked evidence", "blocked")
	e.nextAuto()
	if st := e.readState(id); st.Recoveries != 1 {
		t.Fatalf("state after the blocked outcome = %+v", st)
	}
	if classifier.count() != 0 {
		t.Fatalf("a blocked outcome routes itself: %d calls", classifier.count())
	}
}

type workerSinkUI struct {
	*testkit.FakePorts
	got []coding.WorkerActivity
}

func (u *workerSinkUI) WorkerActivity(activity coding.WorkerActivity) {
	u.got = append(u.got, activity)
}

func TestFeedStreamsTaggedStepsAndAFailedFinish(t *testing.T) {
	dir := t.TempDir()
	ui := &workerSinkUI{FakePorts: testkit.NewFakePorts(dir, dir)}
	feed := coding.CreateFeed(ui, coding.NewWidgets(), "Scout x", filepath.Join(dir, "scout.log"), nil)
	huge := strings.Repeat("line of output\n", 4000)
	feed.Event(llm.LoopEvent{Kind: llm.LoopToolResult, ID: "1", Text: huge})
	feed.Finish("failed: out of turns")
	if len(ui.got) != 2 {
		t.Fatalf("activity = %+v", ui.got)
	}
	step, done := ui.got[0], ui.got[1]
	if step.Worker == "" || step.Worker != done.Worker || step.Label != "Scout x" {
		t.Fatalf("steps of one run must share its id and label: %+v / %+v", step, done)
	}
	if len(step.Text) >= len(huge) || !strings.HasSuffix(step.Text, "line of output\n"+coding.Ellipsis) {
		t.Fatalf("oversized text must be cut on a line boundary, got %d bytes ending %q", len(step.Text), step.Text[len(step.Text)-20:])
	}
	if !done.Done || !done.Failed || done.Summary != "failed: out of turns" {
		t.Fatalf("done = %+v", done)
	}
}
