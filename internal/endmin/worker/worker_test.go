package worker_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

var stampRe = regexp.MustCompile(`^\d\d:\d\d:\d\d$`)

func TestSourcePath(t *testing.T) {
	allowed := []string{"internal/workflow.go", "a/b/c.ts", "Dockerfile", "Makefile", "go.mod", "dir with space/x.py", "pkg+name/y.rs", "@scope/z.mjs", "x-y/z.vue", "README.md", "a/b/c.swift"}
	for _, path := range allowed {
		if !worker.SourcePath(path) {
			t.Fatalf("SourcePath(%q) = false, want true", path)
		}
	}
	blocked := []string{"", ".git/config", "internal/.git-like/x.go", "../x.go", "a//b.go", "node_modules/x.js", "vendor/y.go", "secrets.json", "secret_key.go", "credentials/x.go", "credential.yaml.go", "private_keys/x.go", "private-key.go", "privatekeys/a.go", "a.txt", "a.tar.gz", "x.go/", "/abs/x.go", "a/b(c).go", "a\\b.go", "a\nb.go", "sp ace/x.go/", ".gitignore", "auth.json"}
	for _, path := range blocked {
		if worker.SourcePath(path) {
			t.Fatalf("SourcePath(%q) = true, want false", path)
		}
	}
	if worker.SourcePath("node_modules.go") {
		t.Fatalf("node_modules.go matches the secret-part pattern")
	}
}

func TestSourcePathTable(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"a.go", true},
		{"a.py", true},
		{"Makefile", true},
		{"go.mod", true},
		{"x/Dockerfile", true},
		{".env", false},
		{"a.txt", false},
		{"node_modules/a.js", false},
		{"noext", false},
	}
	for _, tc := range cases {
		if got := worker.SourcePath(tc.path); got != tc.want {
			t.Fatalf("SourcePath(%q) = %t, want %t", tc.path, got, tc.want)
		}
	}
}

func TestTruncateHead(t *testing.T) {
	if got := worker.TruncateHead("abc", 10); got.Content != "abc" || got.Truncated {
		t.Fatalf("short = %+v", got)
	}
	if got := worker.TruncateHead("", 10); got.Content != "" || got.Truncated {
		t.Fatalf("empty = %+v", got)
	}
	if got := worker.TruncateHead("a\nb\n", 10); got.Content != "a\nb\n" || got.Truncated {
		t.Fatalf("trailing newline kept = %+v", got)
	}
	if got := worker.TruncateHead("a\nb\n", 3); got.Content != "a\nb" || !got.Truncated {
		t.Fatalf("trailing newline dropped = %+v", got)
	}
	if got := worker.TruncateHead("abcdef\ngh", 5); got.Content != "" || !got.Truncated {
		t.Fatalf("first line too long = %+v", got)
	}
	if got := worker.TruncateHead("ab\ncd\nef", 6); got.Content != "ab\ncd" || !got.Truncated {
		t.Fatalf("second line overflows = %+v", got)
	}
	if got := worker.TruncateHead("ab\ncd\nef", 8); got.Content != "ab\ncd\nef" || got.Truncated {
		t.Fatalf("exact fit = %+v", got)
	}
	if got := worker.TruncateHead("ab\ncd\ne\n", 7); got.Content != "ab\ncd\ne" || !got.Truncated {
		t.Fatalf("exact fit without trailing = %+v", got)
	}
	many := strings.Repeat("x\n", 2001)
	if got := worker.TruncateHead(many, 1<<20); got.Content != strings.TrimSuffix(strings.Repeat("x\n", 2000), "\n") || !got.Truncated {
		t.Fatalf("line limit = %+v (%d lines)", got, strings.Count(got.Content, "\n")+1)
	}
}

func TestScoutToolsWithGit(t *testing.T) {
	repo := initRepo(t)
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
	files, err := worker.ScoutFiles(ctx, repo, "")
	must(t, err)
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
	if files, err = worker.ScoutFiles(ctx, repo, "zzz"); err != nil || files != "No matching source paths." {
		t.Fatalf("scout_files no match = %q (%v)", files, err)
	}
	if files, err = worker.ScoutFiles(ctx, filepath.Join(repo, "internal"), "workflow"); err != nil || files != "workflow.go" {
		t.Fatalf("scout_files from subdir = %q (%v)", files, err)
	}
	if files, err = worker.ScoutFiles(ctx, t.TempDir(), ""); err != nil || files != "No matching source paths." {
		t.Fatalf("scout_files outside git = %q (%v)", files, err)
	}

	matches, err := worker.ScoutSearch(ctx, repo, "func F", "")
	must(t, err)
	if matches != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("scout_search = %q", matches)
	}
	if matches, err = worker.ScoutSearch(ctx, repo, "F", "internal"); err != nil || matches != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("scoped scout_search = %q (%v)", matches, err)
	}
	if matches, err = worker.ScoutSearch(ctx, repo, "readme", "README.md"); err != nil || matches != "README.md:1: # readme" {
		t.Fatalf("file scout_search = %q (%v)", matches, err)
	}
	if matches, err = worker.ScoutSearch(ctx, repo, "nothing-here-xyz", ""); err != nil || matches != "No matching source lines." {
		t.Fatalf("scout_search no match = %q (%v)", matches, err)
	}
	if matches, err = worker.ScoutSearch(ctx, repo, "token", ""); err != nil || matches != "No matching source lines." {
		t.Fatalf("scout_search skips private files = %q (%v)", matches, err)
	}
	if _, err = worker.ScoutSearch(ctx, repo, "x", "../etc"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("scout_search scope = %v", err)
	}
	if _, err = worker.ScoutSearch(ctx, repo, "x", ".git"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("scout_search hidden scope = %v", err)
	}
	if _, err = worker.ScoutSearch(ctx, repo, "x", "a//b"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("scout_search empty part = %v", err)
	}

	excerpt, err := worker.ScoutRead(ctx, repo, "internal/workflow.go", 3, 1)
	must(t, err)
	if excerpt != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("scout_read = %q", excerpt)
	}
	excerpt, err = worker.ScoutRead(ctx, repo, "internal/workflow.go", 0, 0)
	must(t, err)
	if excerpt != "internal/workflow.go:1: package x\ninternal/workflow.go:2: \ninternal/workflow.go:3: func F() {}\ninternal/workflow.go:4: " {
		t.Fatalf("scout_read defaults = %q", excerpt)
	}
	if excerpt, err = worker.ScoutRead(ctx, repo, "internal/workflow.go", 99, 5); err != nil || excerpt != "No lines in that range." {
		t.Fatalf("scout_read out of range = %q (%v)", excerpt, err)
	}
	if _, err = worker.ScoutRead(ctx, repo, ".git/config", 1, 1); err == nil || err.Error() != "Only working-tree-relative source paths are allowed." {
		t.Fatalf("scout_read guard = %v", err)
	}
	if _, err = worker.ScoutRead(ctx, repo, "missing.go", 1, 1); err == nil || err.Error() != "That file is not readable source." {
		t.Fatalf("scout_read missing = %v", err)
	}
	if _, err = worker.ScoutRead(ctx, repo, "blob.go", 1, 1); err == nil || err.Error() != "That file is not readable source." {
		t.Fatalf("scout_read binary = %v", err)
	}
}

func TestReviewDiffWithGit(t *testing.T) {
	repo := initRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "old\n")
	write(t, filepath.Join(repo, "stable.md"), "same\n")
	commitAll(t, repo)
	write(t, filepath.Join(repo, "retry.go"), "new\n")
	write(t, filepath.Join(repo, "untracked.go"), "package u\n")

	runner := worker.ExecRunner{}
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
		_, err := worker.ReviewDiff(ctx, runner, repo, tc.paths)
		if err == nil || err.Error() != tc.err {
			t.Fatalf("ReviewDiff(%v) = %v, want %q", tc.paths, err, tc.err)
		}
	}
	diff, err := worker.ReviewDiff(ctx, runner, filepath.Join(repo, "sub"), []string{"retry.go"})
	if err == nil {
		t.Fatalf("ReviewDiff from a missing subdir = %q", diff)
	}
	must(t, os.MkdirAll(filepath.Join(repo, "sub"), 0o700))
	diff, err = worker.ReviewDiff(ctx, runner, filepath.Join(repo, "sub"), []string{"retry.go"})
	must(t, err)
	if !strings.Contains(diff, "+++ b/retry.go") || !strings.Contains(diff, "@@ -1 +1 @@") || !strings.Contains(diff, "-old\n+new") || strings.Contains(diff, "stable.md") {
		t.Fatalf("ReviewDiff = %q", diff)
	}
	if _, err = worker.ReviewDiff(ctx, runner, t.TempDir(), []string{"retry.go"}); err == nil || err.Error() != "Scoped review needs a Git worktree." {
		t.Fatalf("ReviewDiff outside git = %v", err)
	}
}

func TestReadChangeNote(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "execution.md")
	cases := []struct {
		size    int
		wantErr bool
	}{
		{0, true}, {1, false}, {4096, false}, {4097, true},
	}
	for _, tc := range cases {
		must(t, os.WriteFile(path, []byte(strings.Repeat("x", tc.size)), 0o600))
		note, err := worker.ReadChangeNote(workflow.New(t.TempDir()), path)
		if tc.wantErr {
			expectError(t, err, "The implementation handoff must contain 1–4096 bytes.")
			continue
		}
		must(t, err)
		if len(note) != tc.size {
			t.Fatalf("note length = %d, want %d", len(note), tc.size)
		}
	}
	if _, err := worker.ReadChangeNote(workflow.New(t.TempDir()), filepath.Join(dir, "missing.md")); err == nil {
		t.Fatalf("missing note must fail")
	}
}

func (e *env) client() *llm.Client {
	deps := e.deps(endmintest.TestPrefs())
	return llm.NewClient(deps.Config.Models, llm.KeyResolver{Providers: deps.Config.Models.Providers, AgentDir: e.agentDir}, deps.Doer)
}

func TestRunScoutLoopsInProcess(t *testing.T) {
	e := newEnv(t)
	repo := initRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "package retry\n\nfunc Retry() {}\n")
	commitAll(t, repo)
	e.llmScript = func(index int, _ map[string]any) string {
		if index == 0 {
			return endmintest.LLMToolCall("call_read", "scout_read", `{"path":"retry.go","line":1,"limit":5}`)
		}
		return endmintest.LLMSubmit("See retry.go:1, retry.go:40 and retry.go:2.\n\n## Findings\nSee retry.go:1.\n\n## Paths\nretry.go\n", "advance")
	}
	client := e.client()
	runner := worker.ExecRunner{}
	result, output, err := worker.RunScout(context.Background(), runner, worker.Config{}, worker.ScoutParams{
		Client: client,
		Model:  ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   "task",
		Cwd:    repo,
		Diff:   reviewDiff,
	})
	must(t, err)
	if result.Code != 0 || !strings.Contains(result.Stdout, "See retry.go:1, retry.go (line unverified) and retry.go:2.") {
		t.Fatalf("result = %+v", result)
	}
	if output == nil || output.Outcome != "advance" {
		t.Fatalf("output = %+v", output)
	}
	for _, name := range e.runner.Names() {
		if name == forbiddenBinary {
			t.Fatalf("the scout must not spawn a subprocess worker: %v", e.runner.Names())
		}
	}

	e.resetLLM()
	e.llmScript = func(int, map[string]any) string {
		return endmintest.LLMSubmit("## Verdict\napprove\n\n## Findings\nreviewed\n", "approve")
	}
	review, reviewOutput, err := worker.RunScout(context.Background(), runner, worker.Config{}, worker.ScoutParams{
		Client: client,
		Model:  ports.ModelRef{Provider: "zai", ID: "glm-5.4"},
		Task:   "review task",
		Cwd:    repo,
		Review: true,
	})
	must(t, err)
	if review.Code != 0 || reviewOutput == nil || reviewOutput.Outcome != "approve" {
		t.Fatalf("review = %+v output = %+v", review, reviewOutput)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.4"}) {
		t.Fatalf("review models = %q", models)
	}
}

func TestRunImplementerShellGuardMode(t *testing.T) {
	e := newEnv(t)
	repo := initRepo(t)
	marker := filepath.Join(repo, "shell-guard-marker")
	script := func(index int, _ map[string]any) string {
		if index == 0 {
			return endmintest.LLMToolCall("call_bash", "bash", `{"command":"python3 -c \"open('shell-guard-marker','w').write('x')\""}`)
		}
		return endmintest.LLMSubmit("## Changes\nNone.\n\n## Checks\nnone\n", "done")
	}
	strict := worker.Config{Models: modelconfig.Config{ShellGuard: &modelconfig.ShellGuard{Mode: modelconfig.GateStrict}}}
	e.llmScript = script
	result, err := worker.RunImplementer(context.Background(), e.runner, strict, e.client(), worker.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo})
	must(t, err)
	if !result.OK {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the strict guard ran the denied command: %v", err)
	}
	e.resetLLM()
	e.llmScript = script
	if _, err := worker.RunImplementer(context.Background(), e.runner, worker.Config{}, e.client(), worker.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the default warn mode did not run the command: %v", err)
	}
}

func TestRunImplementerLoopsInProcess(t *testing.T) {
	e := newEnv(t)
	repo := initRepo(t)
	e.llmScript = func(index int, _ map[string]any) string {
		if index == 0 {
			return endmintest.LLMToolCall("call_write", "write", `{"path":"a.go","content":"package a\n"}`)
		}
		return endmintest.LLMSubmit("## Changes\nWrote a.go.\n\n## Checks\ngo build ./...\n", "done")
	}
	feed := worker.CreateFeed(nil, worker.NewWidgets(), "Implementer x", filepath.Join(t.TempDir(), "implement-1.log"), nil)
	result, err := worker.RunImplementer(context.Background(), e.runner, worker.Config{}, e.client(), worker.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: feed})
	feed.Finish("done")
	must(t, err)
	if !result.OK || result.Edits != 1 || strings.TrimSpace(result.Text) != "## Changes\nWrote a.go.\n\n## Checks\ngo build ./..." || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(repo, "a.go"))
	must(t, err)
	if string(data) != "package a\n" {
		t.Fatalf("a.go = %q", data)
	}
	e.resetLLM()
	if _, err := worker.RunImplementer(context.Background(), e.runner, worker.Config{}, e.client(), worker.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo}); err != nil {
		t.Fatal(err)
	}
	if models := e.llmModels(); len(models) == 0 || slices.ContainsFunc(models, func(model string) bool { return model != "glm-5.4" }) {
		t.Fatalf("implementer models = %q", models)
	}
	e.resetLLM()
	logText, err := os.ReadFile(feed.Path())
	must(t, err)
	if !strings.Contains(string(logText), "→ write {") {
		t.Fatalf("log = %q", logText)
	}

	e.set(func() { e.llmStatus = http.StatusUnauthorized })
	_, err = worker.RunImplementer(context.Background(), e.runner, worker.Config{}, e.client(), worker.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo})
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("auth err = %v, want ErrAuth", err)
	}
	e.set(func() { e.llmStatus = 0 })

	runner := &workertest.Runner{}
	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK(`{"event":"result","result":{"status":"SUCCESS","response":"## Changes\nDone.\n\n## Checks\nnone\n\nOUTCOME: done"}}`), nil
	}
	agy, err := worker.RunImplementer(context.Background(), runner, worker.Config{}, nil, worker.ImplementInput{Key: "antigravity/gemini-4-carbon-medium", Prompt: "prompt", Cwd: repo})
	must(t, err)
	if !agy.OK || agy.Text != "## Changes\nDone.\n\n## Checks\nnone" {
		t.Fatalf("agy result = %+v", agy)
	}
	call, _ := runner.Last()
	want := []string{"--model", "gemini-4-carbon-medium", "--dangerously-skip-permissions", "--output-format", "stream-json", "--print-timeout", "2400s", "--print"}
	if !slices.Equal(call.Args[:len(want)], want) || !strings.Contains(call.Args[len(call.Args)-1], "OUTCOME:") {
		t.Fatalf("agy argv = %q", call.Args)
	}

	runner.Reset()
	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK(`{"event":"result","result":{"status":"SUCCESS","response":"no headings at all"}}`), nil
	}
	_, err = worker.RunImplementer(context.Background(), runner, worker.Config{}, nil, worker.ImplementInput{Key: "antigravity/gemini-4-carbon-medium", Prompt: "prompt", Cwd: repo})
	if !errors.Is(err, pipeline.ErrInvalidOutput) {
		t.Fatalf("invalid handoff err = %v, want ErrInvalidOutput", err)
	}
	if count := countNamedCalls(runner.Calls(), "agy"); count != 3 {
		t.Fatalf("agy calls = %d, want one attempt and two repairs", count)
	}

	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return worker.Result{Code: 1, Stderr: "some " + strings.Repeat("e", 2000)}, nil
	}
	result, err = worker.RunImplementer(context.Background(), runner, worker.Config{}, nil, worker.ImplementInput{Key: "antigravity/gemini-4-carbon-medium", Prompt: "prompt", Cwd: repo})
	must(t, err)
	if result.OK || len([]rune(result.Error)) != 1500 || !strings.HasSuffix(result.Error, "eeee") {
		t.Fatalf("stderr tail = %q", result.Error)
	}
}

func countNamedCalls(calls []workertest.Call, name string) int {
	count := 0
	for _, call := range calls {
		if call.Name == name {
			count++
		}
	}
	return count
}

func TestImplementerPromptSinglePassScoping(t *testing.T) {
	prompt := worker.ImplementerPrompt("  Fix retry  ", "\n1. edit retry.go\n2. edit backoff.go\n", "  Only step 1  ")
	if !strings.Contains(prompt, "Plan (context only; implement only the step or fix assigned in Orchestrator instructions below):\n1. edit retry.go\n2. edit backoff.go") {
		t.Fatalf("plan section = %q", prompt)
	}
	if !strings.Contains(prompt, "Implement only the scope assigned in the Orchestrator instructions for this pass") || !strings.Contains(prompt, "leave unassigned plan steps untouched") {
		t.Fatalf("rules = %q", prompt)
	}
	if !strings.Contains(prompt, "Orchestrator instructions (these take precedence for this pass):\nOnly step 1") {
		t.Fatalf("instructions = %q", prompt)
	}
	if !strings.Contains(prompt, "Task:\nFix retry\n\n") {
		t.Fatalf("task = %q", prompt)
	}
	for _, rule := range []string{"Do not commit, push, or switch branches", "Do not touch unrelated files or revert changes you did not make", "Follow the repository's conventions"} {
		if !strings.Contains(prompt, rule) {
			t.Fatalf("prompt is missing %q: %q", rule, prompt)
		}
	}
	for _, rule := range []string{"Implement only the task, step, or fix assigned in the orchestrator instructions for the current pass", "never implement unassigned or later plan steps"} {
		if !strings.Contains(worker.ImplementerSystemPrompt, rule) {
			t.Fatalf("system prompt is missing %q: %q", rule, worker.ImplementerSystemPrompt)
		}
	}
}

func TestImplementWorker(t *testing.T) {
	e := newEnv(t)
	store := workflow.New(e.agentDir)
	ctx := context.Background()
	run := store.RunDir("run-impl1")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	writeRun(t, store, filepath.Join(run, "03_plan", "output", "plan.md"), "1. edit retry.go\n")

	_, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "do it"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "implement_worker runs only inside the Execute stage of a workflow.")
	e.fake.SetCwd(t.TempDir())
	_, err = e.impl.Execute(ctx, worker.ImplementParams{Prompt: "do it", RunID: "run-impl1"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "This run belongs to a different working directory.")
	e.fake.SetCwd(e.repo)

	e.set(func() {
		e.agyResponse = "## Changes\nDone.\n\n## Checks\nnone\n\nOUTCOME: done"
	})
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(" M retry.go\n"), nil
		}
		return e.exec(call)
	}
	e.runner.Reset()
	done, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-impl1"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "antigravity/gemini-4-carbon-medium" || done.Details["edits"] != 0 {
		t.Fatalf("done = %+v", done)
	}
	artifact := filepath.Join(run, "04_execute", "output", "implement.md")
	if !strings.HasPrefix(done.Text, "Implementation by antigravity/gemini-4-carbon-medium (0 edits). Report: "+artifact) {
		t.Fatalf("done text = %q", done.Text)
	}
	if !strings.Contains(done.Text, "## Changes\nDone.\n\n## Checks\nnone") || !strings.HasSuffix(done.Text, "\n\nWorking tree:\nM retry.go\n\nVerify before finishing: inspect the diff and run the plan's checks."+worker.ImplementNextHint) {
		t.Fatalf("done text = %q", done.Text)
	}
	content, err := store.ReadFile(artifact)
	must(t, err)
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

func prepareImplementRun(e *env, id string) string {
	e.t.Helper()
	store := workflow.New(e.agentDir)
	run := store.RunDir(id)
	writeRun(e.t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(e.t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	return run
}

func TestImplementWorkerFailsOverInChainOrder(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-skip1")
	cfg := endmintest.TestPrefs()
	cfg.Roles[role.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	e.impl = worker.NewImplementWorker(e.deps(cfg))
	ctx := context.Background()
	e.set(func() { e.llmStatus = http.StatusUnauthorized })
	result, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "retry", RunID: "run-skip1"}, nil)
	must(t, err)
	notes, _ := result.Details["notes"].([]string)
	if !result.IsError || result.Details["model"] != "ollama-cloud/kimi-k2.7-code" || len(notes) != 2 || !strings.HasPrefix(notes[0], "zai/glm-5.4: authentication failed") || !strings.HasPrefix(notes[1], "ollama-cloud/kimi-k2.7-code: authentication failed") {
		t.Fatalf("auth result = %+v notes = %v", result, notes)
	}

	blocked, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "retry", RunID: "run-skip1"}, nil)
	must(t, err)
	if !blocked.IsError || !strings.HasPrefix(blocked.Text, "No implementation model is available right now (zai/glm-5.4: authentication failed; ollama-cloud/kimi-k2.7-code: authentication failed).") {
		t.Fatalf("blocked = %+v", blocked)
	}

	e.impl.ClearSkipped()
	e.set(func() { e.llmStatus = 0 })
	done, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "retry", RunID: "run-skip1"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("cleared result = %+v", done)
	}
}

func TestWorkerInventoryExcludesProviders(t *testing.T) {
	e := newEnv(t)
	cfg := endmintest.TestPrefs()
	cfg.Roles[role.Scout] = append(slices.Clone(cfg.Roles[role.Scout]), "cloudflare-workers-ai/@cf/cloudflare/clef-flash")
	cfg.Providers = map[string]modelconfig.Provider{"cloudflare-workers-ai": {Tools: modelconfig.BoolPtr(true)}}
	cfg.ExcludeProviders = []string{"cloudflare-workers-ai", modelconfig.DriverProvider}
	inv := worker.Inventory(e.deps(cfg), context.Background())
	for _, key := range inv.WorkerKeys() {
		if strings.HasPrefix(key, "cloudflare-workers-ai/") {
			t.Fatalf("excluded worker model listed: %q", key)
		}
	}
	if len(inv.AgyKeys()) != 0 || !slices.Contains(inv.WorkerKeys(), "zai/glm-5.4") {
		t.Fatalf("inventory worker = %q, agy = %q", inv.WorkerKeys(), inv.AgyKeys())
	}
}

func TestWorkerInventoryNeedsProvidersAndKeys(t *testing.T) {
	newEnv(t)
	cfg := endmintest.TestPrefs()
	cfg.Providers = map[string]modelconfig.Provider{"zai": {Tools: modelconfig.BoolPtr(true)}}
	keys, err := worker.WorkerModels(context.Background(), cfg, t.TempDir(), nil)
	if err != nil || len(keys) == 0 {
		t.Fatalf("configured providers with keys yield no models")
	}
	cfg.Roles = nil
	if _, err := worker.WorkerModels(context.Background(), cfg, t.TempDir(), nil); err == nil {
		t.Fatalf("an empty worker configuration must report an inventory error")
	}
}

func TestWorkerModelsSkipConfiguredGlobs(t *testing.T) {
	t.Setenv("TEST_WORKER_MODELS_KEY", "key")
	cfg := modelconfig.Config{
		Roles: map[role.Role][]string{role.Scout: {"zai/*", "*/*", "zai/glm-5.4"}},
		Providers: map[string]modelconfig.Provider{
			"zai": {BaseURL: "http://127.0.0.1:1", APIKeyEnv: "TEST_WORKER_MODELS_KEY", Tools: modelconfig.BoolPtr(true)},
		},
	}
	models, err := worker.WorkerModels(context.Background(), cfg, t.TempDir(), nil)
	must(t, err)
	if want := []ports.Model{{Provider: "zai", ID: "glm-5.4"}}; !slices.Equal(models, want) {
		t.Fatalf("models = %+v, want %+v", models, want)
	}
}

func TestImplementWorkerMissingFiles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "x", RunID: "run-none1"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "file does not exist")
	store := workflow.New(e.agentDir)
	writeRun(t, store, filepath.Join(store.RunDir("run-none1"), "cwd.txt"), e.repo)
	_, err = e.impl.Execute(ctx, worker.ImplementParams{Prompt: "x", RunID: "run-none1"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "file does not exist")
}

func TestBrowseLogsEmpty(t *testing.T) {
	e := newEnv(t)
	must(t, e.discover.BrowseLogs(context.Background()))
	if len(e.fake.Notifies) != 1 || e.fake.Notifies[0] != (portstest.NotifyCall{Level: "info", Message: "No worker activity logs yet."}) {
		t.Fatalf("notifies = %+v", e.fake.Notifies)
	}
	if len(e.fake.Editors) != 0 || len(e.promptLabels()) != 0 {
		t.Fatalf("no picker or editor expected")
	}
}

func TestFeedAndWidgets(t *testing.T) {
	ui := &recordUI{}
	widgets := worker.NewWidgets()
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "x.log")
	var updates []string
	feed := worker.CreateFeed(ui, widgets, "Scout m", path, func(text string) { updates = append(updates, text) })
	feed.Add("first line")
	feed.Add("second line   with   spaces")
	feed.Add("")
	feed.Finish("done")
	content, err := os.ReadFile(path)
	must(t, err)
	lines := strings.Split(string(content), "\n")
	if lines[0] != "# Scout m" || !strings.HasPrefix(lines[1], "# started 20") || len(lines) != 7 || !stampRe.MatchString(strings.SplitN(lines[2], " ", 2)[0]) || !strings.HasSuffix(lines[2], " first line") || !strings.HasSuffix(lines[3], " second line   with   spaces") || lines[4] != strings.SplitN(lines[2], " ", 2)[0]+" " || !strings.HasPrefix(lines[5], "# finished 20") || !strings.HasSuffix(lines[5], " (0s): done") || lines[6] != "" {
		t.Fatalf("log = %q", lines)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("log mode: %v %v", info, err)
	}
	if dirInfo, err := os.Stat(filepath.Dir(path)); err != nil || (runtime.GOOS != "windows" && dirInfo.Mode().Perm() != 0o700) {
		t.Fatalf("log dir mode: %v %v", dirInfo, err)
	}
	if len(updates) != 2 || updates[0] != "Scout m · 0s · 0 steps\nlog: "+path || updates[1] != "Scout m · 0s · 3 steps\nfirst line\nsecond line   with   spaces\n\nlog: "+path {
		t.Fatalf("updates = %q", updates)
	}
	if len(ui.widgets) != 3 || ui.widgets[0].Key != "workflow-workers" || len(ui.widgets[1].Lines) != 4 || ui.widgets[1].Lines[0] != "⚙ Scout m · 0s · 3 steps" || ui.widgets[1].Lines[3] != "   " || ui.widgets[2].Lines != nil {
		t.Fatalf("widgets = %+v", ui.widgets)
	}
	if widgets.Lines() != nil {
		t.Fatalf("widgets must be empty after finish")
	}
}

type recordUI struct {
	widgets []portstest.WidgetCall
}

func (u *recordUI) Notify(level, msg string)   {}
func (u *recordUI) SetStatus(key, text string) {}
func (u *recordUI) SetWidget(key string, lines []string) {
	u.widgets = append(u.widgets, portstest.WidgetCall{Key: key, Lines: lines})
}
func (u *recordUI) Select(ctx context.Context, title string, options []string) (string, bool) {
	return "", false
}
func (u *recordUI) Editor(ctx context.Context, title, content string) {}
func (u *recordUI) HasUI() bool                                       { return true }

func TestFeedFinishTwice(t *testing.T) {
	ui := &recordUI{}
	path := filepath.Join(t.TempDir(), "feed.log")
	feed := worker.CreateFeed(ui, worker.NewWidgets(), "Implementer z", path, nil)
	feed.Finish("done")
	feed.Finish("again")
	content, err := os.ReadFile(path)
	must(t, err)
	if n := strings.Count(string(content), worker.FeedFinishedPrefix); n != 1 {
		t.Fatalf("log has %d finished lines: %q", n, content)
	}
	if n := len(ui.widgets); n != 3 {
		t.Fatalf("widgets = %+v, want only the initial, final and cleared renders", ui.widgets)
	}
}

func TestExecRunnerEnv(t *testing.T) {
	runner := worker.ExecRunner{Env: []string{"ENDMIN_TEST_VALUE=from-env"}}
	result, err := runner.Run(context.Background(), "sh", []string{"-c", "printf %s \"$ENDMIN_TEST_VALUE\""}, worker.RunOpts{}, nil)
	must(t, err)
	if result.Stdout != "from-env" || result.Code != 0 {
		t.Fatalf("result = %+v", result)
	}
	override, err := runner.Run(context.Background(), "sh", []string{"-c", `printf %s "$X"`}, worker.RunOpts{Env: []string{"X=y"}}, nil)
	must(t, err)
	if override.Code != 0 || override.Stdout != "y" {
		t.Fatalf("per-run env = %+v", override)
	}
	inherited, err := worker.ExecRunner{}.Run(context.Background(), "sh", []string{"-c", "test -n \"$HOME\""}, worker.RunOpts{}, nil)
	must(t, err)
	if inherited.Code != 0 {
		t.Fatalf("inherited env = %+v", inherited)
	}
	if label := worker.LogLabel("/agent/workflows/endmin/runs/run-abc123/04_execute/output/review-1.log", []byte("# Reviewer x\n# started\n"), time.Date(2026, 12, 6, 15, 4, 5, 0, time.UTC)); label != "3:04:05 PM ● running Reviewer x — run-abc123/04_execute/output/review-1.log" {
		t.Fatalf("label = %q", label)
	}
	if label := worker.LogLabel("/agent/workflows/endmin/logs/x-scout.log", []byte("# Scout y\n# finished\n"), time.Time{}); label != "12:00:00 AM Scout y — x-scout.log" {
		t.Fatalf("label = %q", label)
	}
}

func TestReviewChangesLoopCap(t *testing.T) {
	e := newEnv(t)
	e.stagedRun(true)
	ctx := context.Background()
	e.set(func() {
		e.failedReview = true
		e.llmMarkdown = "## Verdict\nchanges\n\n## Findings\nfix the retry.\n"
		e.llmOutcome = "changes"
	})
	for attempt := range 3 {
		result, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
		must(t, err)
		if result.IsError {
			t.Fatalf("review %d = %+v", attempt, result)
		}
		if strings.Contains(result.Text, worker.ReviewLoopStopText) != (attempt == 2) {
			t.Fatalf("review %d text = %q", attempt, result.Text)
		}
	}

	e.set(func() {
		e.llmMarkdown = ""
		e.llmOutcome = ""
	})
	prepareImplementRun(e, runID)
	blocked, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "another pass", RunID: runID}, nil)
	must(t, err)
	if !blocked.IsError || blocked.Text != worker.ReviewLoopStopText {
		t.Fatalf("a third change round must stop the implementer: %+v", blocked)
	}
}

func TestRunScoutMaxTurnsAdvice(t *testing.T) {
	e := newEnv(t)
	repo := initRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "package retry\n")
	commitAll(t, repo)
	e.llmScript = func(int, map[string]any) string {
		return endmintest.LLMToolCall("call_read", "scout_read", `{"path":"retry.go","line":1,"limit":5}`)
	}
	result, output, err := worker.RunScout(context.Background(), worker.ExecRunner{}, worker.Config{}, worker.ScoutParams{
		Client:  e.client(),
		Model:   ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:    "task",
		Cwd:     repo,
		MaxTurn: 2,
	})
	must(t, err)
	if output != nil || result.Killed || result.Code == 0 {
		t.Fatalf("result = %+v output = %+v", result, output)
	}
	if result.Stderr != fmt.Sprintf(worker.MaxTurnsAdviceFmt, 2) || !strings.Contains(result.Stderr, "narrow the scope") {
		t.Fatalf("stderr = %q", result.Stderr)
	}
}

func TestImplementWorkerMaxTurnsAdvice(t *testing.T) {
	e := newEnv(t)
	e.repo = initRepo(t)
	e.fake.SetCwd(e.repo)
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	commitAll(t, e.repo)
	prepareImplementRun(e, runID)
	cfg := endmintest.TestPrefs()
	cfg.Roles[role.Implementer] = []string{"zai/glm-5.4"}
	e.impl = worker.NewImplementWorker(e.deps(cfg))
	e.llmScript = func(int, map[string]any) string {
		return endmintest.LLMToolCall("call_read", "read_file", `{"path":"retry.go"}`)
	}
	result, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "Fix retry", RunID: runID}, nil)
	must(t, err)
	want := fmt.Sprintf(worker.MaxTurnsAdviceFmt, llm.DefaultMaxTurns)
	if !result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want error %q", result, want)
	}
}

func TestWorkersNeverExecPi(t *testing.T) {
	e := newEnv(t)
	repo := initRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "package retry\n")
	commitAll(t, repo)
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == forbiddenBinary {
			t.Fatalf("a worker executed a subprocess model binary: %+v", call)
		}
		return e.exec(call)
	}
	if _, _, err := worker.RunScout(context.Background(), e.runner, worker.Config{}, worker.ScoutParams{
		Client: e.client(),
		Model:  ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   "task",
		Cwd:    repo,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.RunImplementer(context.Background(), e.runner, worker.Config{}, e.client(), worker.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo}); err != nil {
		t.Fatal(err)
	}
}

func TestRunScoutWithoutGit(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "main.go"), "package main\n")
	e.llmScript = func(int, map[string]any) string {
		return endmintest.LLMSubmit("## Findings\nmain.go is the entry point.\n\n## Paths\nmain.go\n", "advance")
	}
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "git" {
			return worker.Result{Code: 128, Stderr: "fatal: not a git repository"}, nil
		}
		return e.exec(call)
	}
	result, output, err := worker.RunScout(context.Background(), e.runner, worker.Config{}, worker.ScoutParams{
		Client: e.client(),
		Model:  ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   "list the files",
		Cwd:    dir,
	})
	must(t, err)
	if result.Code != 0 || output == nil || output.Outcome != "advance" {
		t.Fatalf("result = %+v output = %+v", result, output)
	}
	if !strings.Contains(result.Stdout, "main.go") {
		t.Fatalf("result = %q", result.Stdout)
	}
}
