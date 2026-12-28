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
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/workers"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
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
			t.Fatalf("glob_files missing %q: %q", want, files)
		}
	}
	for _, banned := range []string{"secret.txt", "node_modules", ".hidden.go", "binary.bin"} {
		if strings.Contains(files, banned) {
			t.Fatalf("glob_files leaked %q: %q", banned, files)
		}
	}
	if files, err = coding.ScoutFiles(ctx, repo, "zzz"); err != nil || files != "No matching source paths." {
		t.Fatalf("glob_files no match = %q (%v)", files, err)
	}
	if files, err = coding.ScoutFiles(ctx, filepath.Join(repo, "internal"), "workflow"); err != nil || files != "workflow.go" {
		t.Fatalf("glob_files from subdir = %q (%v)", files, err)
	}
	if files, err = coding.ScoutFiles(ctx, t.TempDir(), ""); err != nil || files != "No matching source paths." {
		t.Fatalf("glob_files outside git = %q (%v)", files, err)
	}

	matches, err := coding.ScoutSearch(ctx, repo, "func F", "")
	workerMust(t, err)
	if matches != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("grep_search = %q", matches)
	}
	if matches, err = coding.ScoutSearch(ctx, repo, "F", "internal"); err != nil || matches != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("scoped grep_search = %q (%v)", matches, err)
	}
	if matches, err = coding.ScoutSearch(ctx, repo, "readme", "README.md"); err != nil || matches != "README.md:1: # readme" {
		t.Fatalf("file grep_search = %q (%v)", matches, err)
	}
	if matches, err = coding.ScoutSearch(ctx, repo, "nothing-here-xyz", ""); err != nil || matches != "No matching source lines." {
		t.Fatalf("grep_search no match = %q (%v)", matches, err)
	}
	if matches, err = coding.ScoutSearch(ctx, repo, "token", ""); err != nil || matches != "No matching source lines." {
		t.Fatalf("grep_search skips private files = %q (%v)", matches, err)
	}
	if _, err = coding.ScoutSearch(ctx, repo, "x", "../etc"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("grep_search scope = %v", err)
	}
	if _, err = coding.ScoutSearch(ctx, repo, "x", ".git"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("grep_search hidden scope = %v", err)
	}
	if _, err = coding.ScoutSearch(ctx, repo, "x", "a//b"); err == nil || err.Error() != "Use a working-tree-relative source scope." {
		t.Fatalf("grep_search empty part = %v", err)
	}

	excerpt, err := coding.ScoutRead(ctx, repo, "internal/workflow.go", 3, 1)
	workerMust(t, err)
	if excerpt != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("read_file = %q", excerpt)
	}
	excerpt, err = coding.ScoutRead(ctx, repo, "internal/workflow.go", 0, 0)
	workerMust(t, err)
	if excerpt != "internal/workflow.go:1: package x\ninternal/workflow.go:2: \ninternal/workflow.go:3: func F() {}\ninternal/workflow.go:4: " {
		t.Fatalf("read_file defaults = %q", excerpt)
	}
	if excerpt, err = coding.ScoutRead(ctx, repo, "internal/workflow.go", 99, 5); err != nil || excerpt != "No lines in that range." {
		t.Fatalf("read_file out of range = %q (%v)", excerpt, err)
	}
	if _, err = coding.ScoutRead(ctx, repo, ".git/config", 1, 1); err == nil || err.Error() != "Only working-tree-relative source paths are allowed." {
		t.Fatalf("read_file guard = %v", err)
	}
	if _, err = coding.ScoutRead(ctx, repo, "missing.go", 1, 1); !errors.Is(err, coding.ErrScoutReadMissing) {
		t.Fatalf("read_file missing = %v", err)
	}
	if _, err = coding.ScoutRead(ctx, repo, "blob.go", 1, 1); err == nil || err.Error() != "That file is not readable source." {
		t.Fatalf("read_file binary = %v", err)
	}
}

func TestReviewDiffWithGit(t *testing.T) {
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "old\n")
	write(t, filepath.Join(repo, "stable.md"), "same\n")
	commitAll(t, repo)
	write(t, filepath.Join(repo, "retry.go"), "new\n")
	write(t, filepath.Join(repo, "untracked.go"), "package u\n")

	runner := execrun.Runner{}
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
	return llm.NewClient(deps.Config.Models(), llm.KeyResolver{Providers: deps.Config.Models().Providers, AgentDir: e.agentDir}, deps.Doer, nil)
}

func TestRunImplementerShellGuardMode(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	marker := filepath.Join(repo, "shell-guard-marker")
	script := func(index int, _ map[string]any) string {
		if index == 0 {
			return testkit.LLMToolCall("call_python", "run_program", `{"argv":["python3","-c","open('shell-guard-marker','w').write('x')"]}`)
		}
		return testkit.LLMSubmit("## Changes\nNone.\n\n## Checks\nnone\n", "done")
	}
	strict := coding.WorkerConfig{Models: spec.ModelConfig{ShellGuard: &spec.ShellGuard{Mode: spec.GateStrict}}.Now}
	e.llmScript = script
	result, err := coding.RunImplementer(context.Background(), e.runner, strict, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: quietFeed("zai/glm-5.4")})
	workerMust(t, err)
	if !result.OK {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the strict guard ran the denied command: %v", err)
	}
	e.resetLLM()
	e.llmScript = script
	if _, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: quietFeed("zai/glm-5.4")}); err != nil {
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
	feed := worker.NewMonitor(nil, t.TempDir()).Start(spec.Implementer, "zai/glm-5.4", nil)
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
	if _, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: quietFeed("zai/glm-5.4")}); err != nil {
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
	_, err = coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: quietFeed("zai/glm-5.4")})
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("auth err = %v, want ErrAuth", err)
	}
	e.set(func() { e.llmStatus = 0 })

	runner := &Runner{}
	runner.Handler = func(Call) (adapter.Result, error) {
		return OK(`{"event":"result","result":{"status":"SUCCESS","response":"## Changes\nDone.\n\n## Checks\nnone\n\nOUTCOME: done"}}`), nil
	}
	input := coding.ImplementInput{Key: "antigravity/gemini-4-carbon-medium", Prompt: "prompt", Cwd: repo, Feed: quietFeed("antigravity/gemini-4-carbon-medium")}
	agy, err := coding.RunImplementer(context.Background(), runner, coding.WorkerConfig{AgentLoop: agentLoop(runner)}, e.client(), input)
	workerMust(t, err)
	if !agy.OK || agy.Text != "## Changes\nDone.\n\n## Checks\nnone" {
		t.Fatalf("agy result = %+v", agy)
	}
	// Without a way to restrict the agent's process there is no worker: it
	// must not run with tools of its own.
	runner.Reset()
	if _, err := coding.RunImplementer(context.Background(), runner, coding.WorkerConfig{}, e.client(), input); !errors.Is(err, worker.ErrNoAgentLoop) || len(runner.Calls()) != 0 {
		t.Fatalf("err = %v after %d commands, want ErrNoAgentLoop and none", err, len(runner.Calls()))
	}
}

func stageSpanExporter(t *testing.T) (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return tp, exporter
}

func findStageSpan(t *testing.T, exporter *tracetest.InMemoryExporter, name string) tracetest.SpanStub {
	t.Helper()
	spans := exporter.GetSpans()
	for _, span := range spans {
		if span.Name == name {
			return span
		}
	}
	names := make([]string, 0, len(spans))
	for _, span := range spans {
		names = append(names, span.Name)
	}
	t.Fatalf("no span named %q exported; got %v", name, names)
	return tracetest.SpanStub{}
}

func stageSpanAttribute(t *testing.T, span tracetest.SpanStub, key string) string {
	t.Helper()
	for _, attr := range span.Attributes {
		if string(attr.Key) == key {
			return attr.Value.AsString()
		}
	}
	t.Fatalf("span %q has no attribute %q", span.Name, key)
	return ""
}

func TestImplementerEmitsStageSpan(t *testing.T) {
	e := workerNewEnv(t)
	tp, exporter := stageSpanExporter(t)
	if _, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{TracerProvider: tp}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: e.repo, Feed: quietFeed("zai/glm-5.4")}); err != nil {
		t.Fatal(err)
	}
	span := findStageSpan(t, exporter, "endmin.stage "+string(spec.StageImplement))
	if got := stageSpanAttribute(t, span, "endmin.role"); got != spec.Implementer.String() {
		t.Fatalf("implementer span endmin.role = %q, want %q", got, spec.Implementer.String())
	}
}

func TestImplementerFailureEmitsErrorSpan(t *testing.T) {
	e := workerNewEnv(t)
	tp, exporter := stageSpanExporter(t)
	e.set(func() { e.llmStatus = http.StatusUnauthorized })
	if _, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{TracerProvider: tp}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: e.repo, Feed: quietFeed("zai/glm-5.4")}); err == nil {
		t.Fatal("RunImplementer err = nil, want loop failure")
	}
	span := findStageSpan(t, exporter, "endmin.stage "+string(spec.StageImplement))
	if span.Status.Code != codes.Error {
		t.Fatalf("failed implementer span status = %v, want %v", span.Status.Code, codes.Error)
	}
}

func TestScoutEmitsStageSpan(t *testing.T) {
	e := workerNewEnv(t)
	tp, exporter := stageSpanExporter(t)
	if _, _, err := coding.RunScout(context.Background(), e.runner, coding.WorkerConfig{TracerProvider: tp}, coding.ScoutParams{
		Client: e.client(),
		Model:  spec.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   "task",
		Cwd:    e.repo,
		Feed:   quietFeed("zai/glm-5.3-flash"),
	}); err != nil {
		t.Fatal(err)
	}
	span := findStageSpan(t, exporter, "endmin.stage "+string(spec.StageDiscover))
	if got := stageSpanAttribute(t, span, "endmin.role"); got != spec.Scout.String() {
		t.Fatalf("scout span endmin.role = %q, want %q", got, spec.Scout.String())
	}
}

func TestScoutFailureEmitsErrorSpan(t *testing.T) {
	e := workerNewEnv(t)
	tp, exporter := stageSpanExporter(t)
	e.set(func() { e.llmStatus = http.StatusUnauthorized })
	result, _, err := coding.RunScout(context.Background(), e.runner, coding.WorkerConfig{TracerProvider: tp}, coding.ScoutParams{
		Client: e.client(),
		Model:  spec.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   "task",
		Cwd:    e.repo,
		Feed:   quietFeed("zai/glm-5.3-flash"),
	})
	if err != nil {
		t.Fatalf("RunScout err = %v, want nil", err)
	}
	if result.Code == 0 {
		t.Fatalf("RunScout result = %+v, want non-zero code", result)
	}
	span := findStageSpan(t, exporter, "endmin.stage "+string(spec.StageDiscover))
	if span.Status.Code != codes.Error {
		t.Fatalf("failed scout span status = %v, want %v", span.Status.Code, codes.Error)
	}
}

func TestReviewerEmitsStageSpan(t *testing.T) {
	e := workerNewEnv(t)
	tp, exporter := stageSpanExporter(t)
	if _, _, err := coding.RunScout(context.Background(), e.runner, coding.WorkerConfig{TracerProvider: tp}, coding.ScoutParams{
		Client: e.client(),
		Model:  spec.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   reviewTask,
		Cwd:    e.repo,
		Diff:   workerReviewDiff,
		Review: true,
		Feed:   quietFeed("zai/glm-5.3-flash"),
	}); err != nil {
		t.Fatal(err)
	}
	span := findStageSpan(t, exporter, "endmin.stage "+string(spec.StageReview))
	if got := stageSpanAttribute(t, span, "endmin.role"); got != spec.Reviewer.String() {
		t.Fatalf("reviewer span endmin.role = %q, want %q", got, spec.Reviewer.String())
	}
}

func TestImplementWorker(t *testing.T) {
	e := workerNewEnv(t)
	store := openTestStore(e.t, e.agentDir)
	ctx := context.Background()
	run := store.RunDir("run-impl1")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	writeRun(t, store, filepath.Join(run, "03_plan", "output", "plan.md"), "1. edit retry.go\n")

	_, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "do it"}, nil)
	expectResultError(t, adapter.ToolResult{}, err, "implement_worker runs only inside the Execute stage of a workflow.")
	e.fake.SetCwd(t.TempDir())
	_, err = e.impl.Execute(ctx, coding.ImplementParams{Prompt: "do it", RunID: "run-impl1"}, nil)
	expectResultError(t, adapter.ToolResult{}, err, "This run belongs to a different working directory.")
	e.fake.SetCwd(e.repo)

	e.set(func() {
		e.agyResponse = "## Changes\nDone.\n\n## Checks\nnone\n\nOUTCOME: done"
	})
	e.runner.Handler = func(call Call) (adapter.Result, error) {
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
	if strings.Contains(done.Text, "## Changes") || !strings.HasSuffix(done.Text, "Follow the reviewer worker’s verdict and run the plan's checks."+coding.ImplementNextHint) {
		t.Fatalf("done text = %q, want the report left in its file", done.Text)
	}
	content, err := store.ReadFile(artifact)
	workerMust(t, err)
	if !strings.Contains(string(content), "## Changes\nDone.\n\n## Checks\nnone") || !strings.Contains(string(content), "Working tree:\nM retry.go") {
		t.Fatalf("artifact = %q", content)
	}
	if !store.HasWorkerReceipt(e.fake, "run-impl1", "implement") {
		t.Fatalf("implement receipt missing")
	}
	calls := e.runner.Calls()
	agyCall := calls[slices.IndexFunc(calls, func(call Call) bool { return call.Name == "agy" })]
	if !slices.Equal(agyCall.Args[:2], []string{"--model", "gemini-4-carbon-medium"}) {
		t.Fatalf("agy argv = %q", agyCall.Args)
	}
}

func prepareImplementRun(e *workerEnv, id string) string {
	e.t.Helper()
	store := openTestStore(e.t, e.agentDir)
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
	models, err := workers.WorkerModels(context.Background(), cfg, t.TempDir(), nil)
	workerMust(t, err)
	if want := []spec.Model{{Provider: "zai", ID: "glm-5.4"}}; !reflect.DeepEqual(models, want) {
		t.Fatalf("models = %+v, want %+v", models, want)
	}
}

func TestImplementWorkerMissingFiles(t *testing.T) {
	e := workerNewEnv(t)
	ctx := context.Background()
	_, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "x", RunID: "run-none1"}, nil)
	expectResultError(t, adapter.ToolResult{}, err, "file does not exist")
	store := openTestStore(e.t, e.agentDir)
	writeRun(t, store, filepath.Join(store.RunDir("run-none1"), "cwd.txt"), e.repo)
	_, err = e.impl.Execute(ctx, coding.ImplementParams{Prompt: "x", RunID: "run-none1"}, nil)
	expectResultError(t, adapter.ToolResult{}, err, "file does not exist")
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
	runner := execrun.Runner{Env: []string{"ENDMIN_TEST_VALUE=from-env"}}
	result, err := runner.Run(context.Background(), "sh", []string{"-c", "printf %s \"$ENDMIN_TEST_VALUE\""}, adapter.RunOpts{}, nil)
	workerMust(t, err)
	if result.Stdout != "from-env" || result.Code != 0 {
		t.Fatalf("result = %+v", result)
	}
	override, err := runner.Run(context.Background(), "sh", []string{"-c", `printf %s "$X"`}, adapter.RunOpts{Env: []string{"X=y"}}, nil)
	workerMust(t, err)
	if override.Code != 0 || override.Stdout != "y" {
		t.Fatalf("per-run env = %+v", override)
	}
	inherited, err := execrun.Runner{}.Run(context.Background(), "sh", []string{"-c", "test -n \"$HOME\""}, adapter.RunOpts{}, nil)
	workerMust(t, err)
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

func TestReviewChangesStopTheLoopWhenTheReportAndTreeRepeat(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	ctx := context.Background()
	e.set(func() {
		e.failedReview = true
		e.llmMarkdown = "## Verdict\nchanges\n\n## Findings\nfix the retry.\n"
		e.llmOutcome = "changes"
	})
	for attempt := range 2 {
		result, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
		workerMust(t, err)
		if result.IsError {
			t.Fatalf("review %d = %+v", attempt, result)
		}
		if strings.Contains(result.Text, coding.ReviewLoopStopText) != (attempt == 1) {
			t.Fatalf("review %d text = %q, want the stop only when the report and tree repeat", attempt, result.Text)
		}
	}
}

func TestReviewChangesWithANewReportOnTheSameTreeStopTheLoop(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	ctx := context.Background()
	e.set(func() {
		e.failedReview = true
		e.llmOutcome = "changes"
	})
	reports := []string{
		"## Verdict\nchanges\n\n## Findings\nfix the retry.\n",
		"## Verdict\nchanges\n\n## Findings\nfix the cache.\n",
	}
	for attempt, report := range reports {
		e.set(func() { e.llmMarkdown = report })
		result, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
		workerMust(t, err)
		if result.IsError {
			t.Fatalf("review %d = %+v", attempt, result)
		}
		if strings.Contains(result.Text, coding.ReviewLoopStopText) != (attempt == 1) {
			t.Fatalf("review %d text = %q, want the stop when the tree repeats", attempt, result.Text)
		}
	}
}

func TestReviewChangesOnANewTreeWithTheSameReportStopTheLoop(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	ctx := context.Background()
	e.set(func() {
		e.failedReview = true
		e.llmMarkdown = "## Verdict\nchanges\n\n## Findings\nfix the retry.\n"
		e.llmOutcome = "changes"
	})
	bodies := []string{"package retry\n\n// retry\nfirst\n", "package retry\n\n// retry\nsecond\n"}
	for attempt, body := range bodies {
		write(t, filepath.Join(e.repo, "retry.go"), body)
		result, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
		workerMust(t, err)
		if result.IsError {
			t.Fatalf("review %d = %+v", attempt, result)
		}
		if strings.Contains(result.Text, coding.ReviewLoopStopText) != (attempt == 1) {
			t.Fatalf("review %d text = %q, want the stop when the report repeats", attempt, result.Text)
		}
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
	want := coding.MaxTurnsAdvice
	if !result.IsError || !strings.HasPrefix(result.Text, want+"\nActivity log: ") || result.Details["unsubmitted"] != true {
		t.Fatalf("result = %+v, want error %q", result, want)
	}
}

func TestImplementWorkerEditsFilesInAddDirs(t *testing.T) {
	e := workerNewEnv(t)
	prepareImplementRun(e, "run-adddirs1")
	extra := t.TempDir()
	note := filepath.Join(extra, "note.txt")
	write(t, note, "one\n")
	e.fake.SetAddDirs([]string{extra})
	e.useModels(spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"zai/glm-5.4"}}})
	e.llmScript = func(index int, _ map[string]any) string {
		if index == 0 {
			return testkit.LLMToolCall("call_edit", toolloop.EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"one","new":"two"}`, note))
		}
		return testkit.LLMSubmit("## Changes\nEdited note.txt.\n\n## Checks\nnone\n", "done")
	}
	done, err := e.impl.Execute(t.Context(), coding.ImplementParams{Prompt: "Only step 1", RunID: "run-adddirs1"}, nil)
	workerMust(t, err)
	if done.IsError || !strings.Contains(done.Text, "(1 edits)") {
		t.Fatalf("done = %+v, want one edit", done)
	}
	if data, err := os.ReadFile(note); err != nil || string(data) != "two\n" {
		t.Fatalf("add-dir file = %q, err %v", data, err)
	}
}

func TestScoutIsOfferedReadOnlyGitInspect(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "package retry\n")
	commitAll(t, repo)
	_, _, err := coding.RunScout(context.Background(), e.runner, coding.WorkerConfig{}, coding.ScoutParams{
		Client: e.client(),
		Model:  spec.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   "task",
		Cwd:    repo,
		Feed:   quietFeed("zai/glm-5.3-flash"),
	})
	workerMust(t, err)
	_, tools := e.lastRequest(t)
	if !slices.Contains(tools, toolloop.GitInspectToolName) {
		t.Fatalf("scout tools = %v, want %s", tools, toolloop.GitInspectToolName)
	}
	for _, unwanted := range []string{toolloop.RunProgramToolName, toolloop.WriteToolName, toolloop.EditFileToolName} {
		if slices.Contains(tools, unwanted) {
			t.Fatalf("scout tools = %v, must not include %s", tools, unwanted)
		}
	}
}

func TestReviewerIsOfferedReadOnlyGitInspect(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "package retry\n")
	commitAll(t, repo)
	_, _, err := coding.RunScout(context.Background(), e.runner, coding.WorkerConfig{}, coding.ScoutParams{
		Client: e.client(),
		Model:  spec.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		Task:   reviewTask,
		Cwd:    repo,
		Diff:   workerReviewDiff,
		Review: true,
		Feed:   quietFeed("zai/glm-5.3-flash"),
	})
	workerMust(t, err)
	_, tools := e.lastRequest(t)
	if !slices.Contains(tools, toolloop.GitInspectToolName) {
		t.Fatalf("reviewer tools = %v, want %s", tools, toolloop.GitInspectToolName)
	}
	for _, unwanted := range []string{toolloop.RunProgramToolName, toolloop.WriteToolName, toolloop.EditFileToolName} {
		if slices.Contains(tools, unwanted) {
			t.Fatalf("reviewer tools = %v, must not include %s", tools, unwanted)
		}
	}
}

func TestImplementerIsOfferedWaitUntil(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	_, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: quietFeed("zai/glm-5.4")})
	workerMust(t, err)
	_, tools := e.lastRequest(t)
	if !slices.Contains(tools, toolloop.WaitUntilToolName) {
		t.Fatalf("implementer tools = %v, want %s", tools, toolloop.WaitUntilToolName)
	}
}

func TestWorkersNeverExecPi(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "retry.go"), "package retry\n")
	commitAll(t, repo)
	e.runner.Handler = func(call Call) (adapter.Result, error) {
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
		Feed:   quietFeed("zai/glm-5.3-flash"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: quietFeed("zai/glm-5.4")}); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverPathsLinesAreCheckedAgainstWhatTheScoutRead(t *testing.T) {
	e := workerNewEnv(t)
	e.repo = workerInitRepo(t)
	e.fake.SetCwd(e.repo)
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n\nfunc a() {}\nfunc b() {}\nfunc c() {}\nfunc d() {}\nfunc e() {}\n")
	commitAll(t, e.repo)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Scout] = []string{"zai/glm-5.3-flash"}
	e.discover = coding.NewDiscoverWorker(e.deps(cfg))
	e.set(func() {
		e.llmScript = func(index int, _ map[string]any) string {
			if index == 0 {
				return testkit.LLMToolCall("call_read", "read_file", `{"path":"retry.go","offset":1,"limit":5}`)
			}
			return ""
		}
		e.llmValue = `{"paths":[{"path":"retry.go","lines":"4-9","note":"the retry loop"}]}`
	})
	scout, err := e.discover.Execute(context.Background(), coding.DiscoverParams{Prompt: "Map the retry code"}, nil)
	workerMust(t, err)
	if scout.IsError || !strings.Contains(scout.Text, "## Paths\n- retry.go:4 the retry loop") {
		t.Fatalf("scout text = %q, want the path value with its unread end line 9 dropped", scout.Text)
	}
}

func TestReviewFindingsValueRendersCitedFindingsInResultAndArtifact(t *testing.T) {
	e := workerNewEnv(t)
	run := e.stagedRun(true)
	store := openTestStore(e.t, e.agentDir)
	e.set(func() {
		e.failedReview = true
		e.llmScript = func(_ int, req map[string]any) string { return inspectPatch(req) }
		e.llmMarkdown = "## Verdict\nchanges\n\n## Findings\nfix the retry.\n"
		e.llmOutcome = "changes"
		e.llmValue = `{"findings":[{"path":"retry.go","line":4,"problem":"drops the error"},{"path":"retry.go","line":40,"problem":"has no test"}]}`
	})
	result, err := e.discover.Execute(context.Background(), reviewParams("retry.go"), nil)
	workerMust(t, err)
	const cited = "## Cited findings\n- retry.go:4 drops the error\n- retry.go (line unverified) has no test"
	if result.IsError || !strings.Contains(result.Text, cited) {
		t.Fatalf("review text = %q, want %q", result.Text, cited)
	}
	content, err := store.ReadFile(filepath.Join(run, "04_execute", "output", "review.md"))
	workerMust(t, err)
	if !strings.Contains(string(content), cited) {
		t.Fatalf("review.md = %q, want %q", content, cited)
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
		return testkit.LLMToolCall("call_read", "read_file", `{"path":"retry.go","offset":1,"limit":5}`)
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
	e.set(func() {
		e.failedReview = true
		e.llmScript = func(_ int, req map[string]any) string { return inspectPatch(req) }
		e.llmMarkdown = "## Verdict\napprove\n\n## Findings\nVerified the retry in retry.go."
	})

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
	e.runner.Handler = func(call Call) (adapter.Result, error) {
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
	e.set(func() { e.agyFailure = &adapter.Result{Code: 1, Stderr: "429 rate limit exceeded"} })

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

func implementUnchecked(t *testing.T, runID string, reply func(index int, request map[string]any) string) (*workerEnv, adapter.ToolResult) {
	t.Helper()
	e := workerNewEnv(t)
	must(t, os.WriteFile(filepath.Join(e.repo, "go.mod"), []byte("module example.com/retry\n"), 0o600))
	prepareImplementRun(e, runID)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	e.impl = coding.NewImplementWorker(e.deps(cfg))
	e.set(func() { e.llmScript = reply })
	result, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Step 1", RunID: runID}, nil)
	workerMust(t, err)
	return e, result
}

func TestAFallbackModelCannotSubmitTheUncheckedEditOfAFailedOne(t *testing.T) {
	e, result := implementUnchecked(t, "run-carry1", func(index int, _ map[string]any) string {
		switch index {
		case 0:
			return testkit.LLMToolCall("call_write", toolloop.WriteToolName, `{"path":"prompt.md","content":"embedded"}`)
		case 1:
			return `{"error":{"message":"the provider broke"}}`
		}
		return ""
	})
	if models := e.llmModels(); !slices.Contains(models, "kimi-k2.7-code") {
		t.Fatalf("models = %q, want the second model to take over", models)
	}
	if !result.IsError || !strings.Contains(result.Text, "Implementation unverified: ") {
		t.Fatalf("result = %+v, want the edit of the failed model to need a check still", result)
	}
}

func TestAnUnverifiedReportThatReadsLikeAnOverloadIsNotTriedAgain(t *testing.T) {
	var attempts atomic.Int32
	e, result := implementUnchecked(t, "run-carry2", func(_ int, request map[string]any) string {
		messages, _ := request["messages"].([]any)
		answered := slices.ContainsFunc(messages, func(message any) bool {
			fields, _ := message.(map[string]any)
			return fields["role"] == "tool"
		})
		if !answered {
			attempts.Add(1)
			return testkit.LLMToolCall("call_move", toolloop.RunProgramToolName, `{"argv":["git","mv","-k","retry.go","500.html"]}`)
		}
		return testkit.LLMSubmit("## Changes\nAdded 500.html for an overloaded server.\n\n## Checks\nnone\n", "done")
	})
	if !result.IsError || !strings.Contains(result.Text, "Implementation unverified: ") {
		t.Fatalf("result = %+v, want the renamed file reported as unverified", result)
	}
	if models := e.llmModels(); attempts.Load() != 1 || slices.Contains(models, "kimi-k2.7-code") {
		t.Fatalf("attempts = %d, models = %q, want one attempt since the provider was not overloaded", attempts.Load(), models)
	}
}

func TestAModelIsBackWhenItsProviderSaysTheQuotaResets(t *testing.T) {
	e := workerNewEnv(t)
	prepareImplementRun(e, "run-quota2")
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4"}
	e.impl = coding.NewImplementWorker(e.deps(cfg))
	implementStatusHandler(e)
	for _, pass := range []struct {
		reset   string
		skipped int
	}{{"0h0m0.001s", 0}, {"91h57m14s", 1}} {
		e.set(func() {
			e.agyFailure = &adapter.Result{Code: 1, Stderr: "Third-party quota reached. Resets in " + pass.reset + "."}
		})
		_, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Step 1", RunID: "run-quota2"}, nil)
		workerMust(t, err)
		e.set(func() { e.agyFailure = nil })
		time.Sleep(5 * time.Millisecond)
		done, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Step 2", RunID: "run-quota2"}, nil)
		workerMust(t, err)
		if notes, _ := done.Details["notes"].([]string); len(notes) != pass.skipped {
			t.Fatalf("after a quota that resets in %s: %q", pass.reset, notes)
		}
	}
}

func TestImplementWorkerWalkIsExhausted(t *testing.T) {
	e := workerNewEnv(t)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	impl := coding.NewImplementWorker(e.deps(cfg))
	tried := 0
	var notes []string
	_, err := coding.WalkImplementer(impl, context.Background(), failover.NewLedger(nil), &notes, func(string) error {
		tried++
		return failover.With(failover.Provider, errors.New("boom"))
	})
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) || exhausted.Slot != "implementer" || len(exhausted.Attempts) != 2 || tried != 2 {
		t.Fatalf("err = %v tried = %d notes = %q", err, tried, notes)
	}
}

// backendRunner adapts the worker's test runner to the narrow command runner
// the backend registry asks for, so agy discovery and worker execution stay
// deterministic without an agy binary on the machine.
type backendRunner struct{ runner adapter.Runner }

func (r backendRunner) Run(ctx context.Context, name string, args []string, cwd string, stdin string) (string, string, error) {
	result, err := r.runner.Run(ctx, name, args, adapter.RunOpts{Cwd: cwd, Timeout: time.Minute, MaxBuffer: 1 << 20}, nil)
	return result.Stdout, result.Stderr, err
}

// noAntigravityDeps wires the run registry with a policy that refuses every
// antigravity provider, the way core.WithoutAntigravity() does for a real run.
func noAntigravityDeps(e *workerEnv, models spec.ModelConfig) coding.Deps {
	deps := e.deps(models)
	deps.Registry = agent.NewBackendRegistry(agent.BackendDeps{
		Config: deps.Config.Models(),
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
		Feed:   quietFeed("antigravity/gemini-x"),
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
	cfg := coding.Config{AgentDir: e.agentDir, Models: e.withLLM(testkit.TestPrefs()).Now, Scope: classifier}
	if sink != nil {
		cfg.Events = sink.record
	}
	e.engine = newTestEngine(e.t, e.fake, e.runner, llm.DefaultDoer(), cfg)
}

func TestVerdictReviseReopensTheStageWithTheReason(t *testing.T) {
	e := newEnv(t)
	reasons := []string{"cite the failing tests", "name the skipped package"}
	bodies := []string{"# Handoff research first", "# Handoff research second"}
	classifier := &fakeClassifier{verdict: spec.VerdictRevise, reason: reasons[0]}
	sink := &eventSink{}
	e.classifyWith(classifier, sink)
	id := e.startResearch(startPrompt)
	for round := range 2 {
		classifier.set(spec.VerdictRevise, reasons[round])
		e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
		e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
		e.handoff(bodies[round], "advance")
		e.nextAuto()
		st := e.readState(id)
		if st.Stage != workflow.StageResearch || st.Outcome != "" || st.Revises != round+1 {
			t.Fatalf("round %d: state = %+v, want the stage re-opened with %d revisions", round+1, st, round+1)
		}
		want := fmt.Sprintf(workflow.ReviseHeadFmt, workflow.Stages[workflow.StageResearch].Label, reasons[round])
		if last := e.lastMessage(); !strings.HasPrefix(last.Text, want) || !strings.Contains(last.Text, e.repairMessage()) {
			t.Fatalf("round %d: revision message = %q, want %q plus the repair text", round+1, last.Text, want)
		}
		if got := e.readFile(e.store.RunDir(id) + "/overrides.md"); !strings.Contains(got, fmt.Sprintf(") %s\n", reasons[round])) || !strings.Contains(got, "- ("+fmt.Sprintf(workflow.ReviseLabelFmt, "Research")+", attempt ") {
			t.Fatalf("round %d: overrides.md = %q", round+1, got)
		}
	}
	classifier.set(spec.VerdictAccept, "fits")
	e.advanceWithReceipt("advance")
	e.nextAuto()
	if st := e.readState(id); st.Stage != workflow.StageDesign {
		t.Fatalf("after distinct revisions the outcome route must advance: %+v", st)
	}
	if classifier.count() != 3 {
		t.Fatalf("judge calls = %d, want 3", classifier.count())
	}
	verdicts := sink.verdicts()
	if len(verdicts) != 3 {
		t.Fatalf("verdict events = %+v", verdicts)
	}
	for i := range 2 {
		verdict := verdicts[i]
		if verdict.Stage != "research" || verdict.Verdict != string(spec.VerdictRevise) || verdict.Reason != reasons[i] {
			t.Fatalf("verdict event %d = %+v", i, verdict)
		}
	}
	if out := classifier.outputs[0]; out.Stage != spec.StageResearch || out.Outcome != spec.OutcomeAdvance || !strings.Contains(out.Markdown, "# Handoff research first") {
		t.Fatalf("judge saw %+v, want the accepted research output", out)
	}
	if !strings.Contains(classifier.tasks[0], startPrompt) {
		t.Fatalf("judge task = %q, want the run task", classifier.tasks[0])
	}
}

func TestRepeatedJudgeReasonAdvancesEvenWithNewHandoff(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: spec.VerdictRevise, reason: "cite failing test 1"}
	e.classifyWith(classifier, nil)
	id := e.startResearch(startPrompt)
	e.advanceWithReceipt("advance")
	e.nextAuto()
	if st := e.readState(id); st.Stage != workflow.StageResearch || st.Revises != 1 {
		t.Fatalf("state after first revision = %+v", st)
	}
	classifier.set(spec.VerdictRevise, "cite failing test 2")
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
	e.handoff("# Handoff research second", "advance")
	e.nextAuto()
	if st := e.readState(id); st.Stage != workflow.StageDesign {
		t.Fatalf("state after repeated normalized reason = %+v, want the route advanced", st)
	}
}

func TestRepeatedJudgeHandoffAdvancesEvenWithNewReason(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: spec.VerdictRevise, reason: "cite the failing tests"}
	e.classifyWith(classifier, nil)
	id := e.startResearch(startPrompt)
	e.advanceWithReceipt("advance")
	e.nextAuto()
	classifier.set(spec.VerdictRevise, "name the skipped package")
	e.advanceWithReceipt("advance")
	e.nextAuto()
	if st := e.readState(id); st.Stage != workflow.StageDesign {
		t.Fatalf("state after repeated handoff = %+v, want the route advanced", st)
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

func (e *workerEnv) useModels(models spec.ModelConfig) {
	e.t.Helper()
	e.useInventory(workerTestPiInventory(), defaultAgyListing, models)
}

func (e *workerEnv) useInventory(keys []string, agy string, models spec.ModelConfig) {
	e.t.Helper()
	e.fake.AvailableFn = workerListModels(keys...)
	e.set(func() { e.agyListing = agy })
	if models.Providers == nil {
		models.Providers = map[string]spec.Provider{}
	}
	for _, key := range keys {
		provider, _, ok := strings.Cut(key, "/")
		if !ok || provider == "" {
			continue
		}
		if _, exists := models.Providers[provider]; !exists {
			models.Providers[provider] = spec.Provider{Tools: spec.BoolPtr(true)}
		}
	}
	deps := e.deps(models)
	e.discover = coding.NewDiscoverWorker(deps)
	e.impl = coding.NewImplementWorker(deps)
}

func TestDiscoverWorkerRequestedModelMustBeListed(t *testing.T) {
	e := workerNewEnv(t)
	e.useModels(testkit.TestPrefs())
	ctx := context.Background()

	_, err := e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map", Model: "zai/not-listed"}, nil)
	expectResultError(t, adapter.ToolResult{}, err, `model "zai/not-listed" is not an available model. Available: Worker models zai/glm-5.3-flash, zai/glm-5.4, ollama-cloud/mimo-v2.6-flash, opencode-go/mimo-v2.6-flash, ollama-cloud/kimi-k2.7-code, or opencode-go/deepseek-v4.1-flash; Antigravity models gemini-4-hydrogen-low or gemini-4-carbon-medium.`)
	if calls := e.runner.Calls(); len(calls) != 0 {
		t.Fatalf("a rejected request must dispatch nothing: %+v", calls)
	}

	e.resetLLM()
	_, err = e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map", Model: "glm-5.3-flash"}, nil)
	workerMust(t, err)
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.3-flash"}) {
		t.Fatalf("scout models = %q", models)
	}
	e.useInventory(workerTestPiInventory(), defaultAgyListing+"glm-5.3-flash\tAlso on agy\n", testkit.TestPrefs())
	_, err = e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map", Model: "glm-5.3-flash"}, nil)
	expectResultError(t, adapter.ToolResult{}, err, `model "glm-5.3-flash" matches several available models; name it as provider/id: zai/glm-5.3-flash or antigravity/glm-5.3-flash`)
}

func TestDiscoverWorkerWithoutPreferencesFollowsTheInventory(t *testing.T) {
	e := workerNewEnv(t)
	e.useInventory([]string{"ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash"}, "gemini-x\tGemini X\n", spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Scout:     {"ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash"},
		spec.Reviewer:  {"antigravity/gemini-x", "zai/glm-5.4"},
		spec.Compactor: {"zai/glm-5.3-flash"},
	}})
	e.stagedRun(true)
	ctx := context.Background()

	scout, err := e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map the architecture"}, nil)
	workerMust(t, err)
	if scout.Details["model"] != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("without scout preferences the first listed worker model runs: %+v", scout)
	}
	review, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
	workerMust(t, err)
	if review.Details["model"] != "gemini-x" {
		t.Fatalf("without Antigravity preferences the first listed agy model reviews: %+v", review)
	}

	e.useInventory(nil, "", spec.ModelConfig{})
	blocked, err := e.discover.Execute(ctx, coding.DiscoverParams{Prompt: "Map the architecture"}, nil)
	workerMust(t, err)
	if !blocked.IsError || !strings.HasPrefix(blocked.Text, "No scout model is available right now (") {
		t.Fatalf("empty chain = %+v", blocked)
	}
}

func TestImplementWorkerCustomChain(t *testing.T) {
	e := workerNewEnv(t)
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"zai/glm-5.4", "antigravity/gemini-4-carbon-medium"}}}
	e.useModels(cfg)
	store := openTestStore(e.t, e.agentDir)
	run := store.RunDir("run-cstm1")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	ctx := context.Background()

	e.runner.Reset()
	done, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "Only step 1", RunID: "run-cstm1"}, nil)
	workerMust(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("done = %+v, want the first configured implementer", done)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.4"}) {
		t.Fatalf("implementer models = %q", models)
	}

	e.t.Setenv(spec.APIKeyEnvName("zai"), "")
	e.runner.Reset()
	blocked, err := e.impl.Execute(ctx, coding.ImplementParams{Prompt: "Only step 1", RunID: "run-cstm1"}, nil)
	workerMust(t, err)
	if blocked.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("blocked = %+v, want the next configured model", blocked)
	}
	notes, _ := blocked.Details["notes"].([]string)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "zai/glm-5.4: no API key") {
		t.Fatalf("notes = %q, want the configured order", notes)
	}
	if names := e.runner.Names(); !slices.Contains(names, "agy") {
		t.Fatalf("commands = %v, want the Gemini implementer after the keyless chain head", names)
	}

	runner := &Runner{}
	runner.Handler = func(Call) (adapter.Result, error) {
		return adapter.Result{Code: 1, Killed: true}, nil
	}
	killed, err := coding.RunImplementer(ctx, runner, coding.WorkerConfig{AgentLoop: agentLoop(runner)}, &llm.Client{}, coding.ImplementInput{Key: "antigravity/gemini-x", Prompt: "prompt", Cwd: e.repo, Feed: quietFeed("antigravity/gemini-x")})
	if !errors.Is(err, context.DeadlineExceeded) || killed.OK {
		t.Fatalf("a worker that ran out of time: %+v, %v", killed, err)
	}
	call, _ := runner.Last()
	if call.Name != "agy" || !slices.Equal(call.Args[:2], []string{"--model", "gemini-x"}) {
		t.Fatalf("an Antigravity key runs agy: %q", call.Args)
	}
}

func TestImplementWorkerMarksAPassWithNoModel(t *testing.T) {
	e := workerNewEnv(t)
	e.useModels(spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"zai/glm-5.4"}}})
	e.t.Setenv(spec.APIKeyEnvName("zai"), "")
	store := openTestStore(e.t, e.agentDir)
	run := store.RunDir("run-nomdl")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix retry\n")
	res, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Only step 1", RunID: "run-nomdl"}, nil)
	workerMust(t, err)
	if !res.IsError || res.Details[coding.DetailNoModel] != true {
		t.Fatalf("res = %+v, want a failed pass marked as finding no model", res)
	}
}

func TestARuleBrokenByTheImplementerComesBack(t *testing.T) {
	testkit.RequireGit(t)
	e := workerNewEnv(t)
	e.repo = workerInitRepo(t)
	e.fake.SetCwd(e.repo)
	prepareImplementRun(e, "run-rules1")
	e.runner.Handler = func(call Call) (adapter.Result, error) {
		if call.Name != "git" {
			return e.exec(call)
		}
		return execrun.Runner{}.Run(t.Context(), call.Name, call.Args, call.Opts, nil)
	}
	e.useModels(spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"zai/glm-5.4"}}})
	var results []string
	e.llmScript = func(index int, request map[string]any) string {
		if index == 0 {
			return testkit.LLMToolCall("call_write", "write", `{"path":"retry_rules.go","content":"package a\n\n// TODO: retry\nvar tries = 1\n"}`)
		}
		messages, _ := request["messages"].([]any)
		last, _ := messages[len(messages)-1].(map[string]any)
		content, _ := last["content"].(string)
		results = append(results, content)
		return testkit.LLMSubmit("## Changes\nWrote retry_rules.go.\n\n## Checks\nnone\n", "done")
	}
	done, err := e.impl.Execute(t.Context(), coding.ImplementParams{Prompt: "Only step 1", RunID: "run-rules1"}, nil)
	workerMust(t, err)
	const finding = "retry_rules.go:3 placeholder"
	if len(results) != 2 || !strings.Contains(results[0], finding) || !strings.Contains(results[1], finding) {
		t.Fatalf("the worker read %q, want the finding after its edit and after its first report", results)
	}
	if done.IsError || !strings.Contains(done.Text, finding) {
		t.Fatalf("done = %+v, want the finding for the orchestrator", done)
	}
}

func TestARuleExplainedInTheDeviationsValueIsAccepted(t *testing.T) {
	testkit.RequireGit(t)
	e := workerNewEnv(t)
	e.repo = workerInitRepo(t)
	e.fake.SetCwd(e.repo)
	prepareImplementRun(e, "run-rules2")
	e.runner.Handler = func(call Call) (adapter.Result, error) {
		if call.Name != "git" {
			return e.exec(call)
		}
		return execrun.Runner{}.Run(t.Context(), call.Name, call.Args, call.Opts, nil)
	}
	e.useModels(spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"zai/glm-5.4"}}})
	e.llmScript = func(index int, _ map[string]any) string {
		if index == 0 {
			return testkit.LLMToolCall("call_write", "write", `{"path":"retry_rules.go","content":"package a\n\n// TODO: retry\nvar tries = 1\n"}`)
		}
		return testkit.LLMSubmitValue("## Changes\nWrote retry_rules.go.\n\n## Checks\nnone\n", "done", `{"deviations":[{"path":"retry_rules.go","why":"the placeholder TODO stays until the retry is released"}]}`)
	}
	done, err := e.impl.Execute(t.Context(), coding.ImplementParams{Prompt: "Only step 1", RunID: "run-rules2"}, nil)
	workerMust(t, err)
	if models := e.llmModels(); len(models) != 2 {
		t.Fatalf("the worker was asked %d times, want 2: the value names the file under Deviations, so the first report is accepted and the rules gate asks nothing more", len(models))
	}
	if done.IsError {
		t.Fatalf("done = %+v, want the implementation accepted", done)
	}
	store := openTestStore(e.t, e.agentDir)
	report, err := store.ReadFile(filepath.Join(store.StageOutput("run-rules2", 3), "implement.md"))
	workerMust(t, err)
	if !strings.Contains(string(report), "## Deviations\n- retry_rules.go: the placeholder TODO stays until the retry is released") {
		t.Fatalf("implement.md = %q, want the Deviations section from the value", report)
	}
}

func TestRunImplementerReportsDeviationsFromTheValue(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	e.llmScript = func(int, map[string]any) string {
		return testkit.LLMSubmitValue("## Changes\nWrote a.go.\n\n## Checks\ngo build ./...\n", "done", `{"deviations":[{"path":"a.go","why":"the helper needed a file"}]}`)
	}
	feed := worker.NewMonitor(nil, t.TempDir()).Start(spec.Implementer, "zai/glm-5.4", nil)
	result, err := coding.RunImplementer(context.Background(), e.runner, coding.WorkerConfig{}, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: feed})
	feed.Finish("done")
	workerMust(t, err)
	if !result.OK || !strings.Contains(result.Text, "## Deviations\n- a.go: the helper needed a file") {
		t.Fatalf("result = %+v, want the Deviations section from the value", result)
	}
}

func TestImplementersAndThePrimaryKnowTheRules(t *testing.T) {
	const rule = "**No comments.**"
	if prompt := coding.ImplementerPrompt("task", "plan", "step"); !strings.Contains(prompt, rule) {
		t.Fatal("the implementer is not told the rules")
	}
	if !strings.Contains(coding.Type().Prompt.String(), rule) {
		t.Fatal("the primary model is not told the rules")
	}
}

func TestAnAgyReviewerReadsItsDiffWholeFromAFile(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Reviewer] = []string{"antigravity/gemini-4-hydrogen-low"}
	e.discover = coding.NewDiscoverWorker(e.deps(cfg))
	var prompt string
	e.set(func() { e.agyResponse = "## Verdict\napprove\n\n## Findings\nnone" })
	e.runner.Handler = func(call Call) (adapter.Result, error) {
		if call.Name == "agy" && !slices.Contains(call.Args, "models") {
			prompt = call.Args[len(call.Args)-1]
		}
		return e.exec(call)
	}
	diff := "diff --git a/a.go b/a.go\n" + strings.Repeat("+a\n", 60000) + "diff --git a/z.go b/z.go\n+z\n"
	params := coding.DiscoverParams{Prompt: "Verify it", Stage: "review", RunID: runID, Verify: &coding.VerifyInput{Handoff: "handoff", Diff: diff}}
	_, err := e.discover.Execute(context.Background(), params, nil)
	workerMust(t, err)
	store := openTestStore(e.t, e.agentDir)
	path := filepath.Join(store.RunDir(runID), "review-diff.patch")
	saved, err := store.ReadFile(path)
	workerMust(t, err)
	if string(saved) != diff {
		t.Fatalf("saved diff is %d bytes, want the whole %d", len(saved), len(diff))
	}
	if strings.Contains(prompt, "+a\n+a\n") || !strings.Contains(prompt, path) || !strings.Contains(prompt, "a.go\nz.go") {
		t.Fatalf("the prompt must name the saved diff and its files instead of inlining it: %d bytes", len(prompt))
	}
}

func TestACPReviewerReportsEveryFindingInOneReview(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	host := testkit.NewACPHost()
	host.SetScript(testkit.Script{MessageChunks: []string{"## Verdict\napprove\n\n## Findings\nnone"}})
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Reviewer] = []string{"acp/reviewer"}
	cfg.Providers = map[string]spec.Provider{"acp": {Kind: spec.ProviderKindACP, Command: "acp", Models: []string{"reviewer"}}}
	deps := e.deps(cfg)
	models := deps.Config.ModelConfig()
	provider := models.Providers["acp"]
	provider.BaseURL = ""
	models.Providers["acp"] = provider
	deps.Config.Models = models.Now
	deps.Registry = agent.NewBackendRegistry(agent.BackendDeps{Config: models, Starter: host.Starter()})
	e.discover = coding.NewDiscoverWorker(deps)
	task := fmt.Sprintf(coding.PassReviewTaskFmt, "Implement the pass", "retry.go", coding.PassReviewNone)
	params := coding.DiscoverParams{Prompt: task, Stage: "review", RunID: runID, Verify: &coding.VerifyInput{Pass: true, Handoff: "handoff", Diff: "diff --git a/retry.go b/retry.go\n+new\n"}}
	_, err := e.discover.Execute(t.Context(), params, nil)
	workerMust(t, err)
	fake := host.Fake()
	if fake == nil {
		t.Fatal("no ACP reviewer was started")
	}
	prompts := testkit.PromptTexts(fake.Prompts())
	if len(prompts) != 1 || !strings.Contains(prompts[0], "Report every finding, including missing tests, in one review.") {
		t.Fatalf("ACP reviewer prompts = %q, want the report-every-finding instruction", prompts)
	}
}

func TestReviewerCanReadBothFilesNamedInItsPrompt(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Reviewer] = []string{"zai/glm-5.4"}
	e.discover = coding.NewDiscoverWorker(e.deps(cfg))
	store := openTestStore(e.t, e.agentDir)
	e.llmScript = func(index int, req map[string]any) string {
		switch index {
		case 0, 1:
			if !strings.Contains(fmt.Sprint(req["tools"]), "read_file") {
				t.Error("reviewer lacks read_file")
			}
			name := []string{"review-handoff.md", "review-diff.patch"}[index]
			return testkit.LLMToolCall(fmt.Sprintf("read%d", index), "read_file", fmt.Sprintf(`{"path":%q}`, filepath.Join(store.RunDir(runID), name)))
		}
		return ""
	}
	params := coding.DiscoverParams{Prompt: "Verify it", Stage: "review", RunID: runID, Verify: &coding.VerifyInput{Handoff: "unsaved review handoff", Diff: "diff --git a/cache.go b/cache.go\n+unique review change\n"}}
	_, err := e.discover.Execute(t.Context(), params, nil)
	workerMust(t, err)
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.llmRequests) < 3 {
		t.Fatal("review did not finish reading both inputs")
	}
	messages := fmt.Sprint(e.llmRequests[2]["messages"])
	for _, want := range []string{"unsaved review handoff", "unique review change", "positive control", "edits after verification"} {
		if !strings.Contains(messages, want) {
			t.Errorf("reviewer did not receive %q", want)
		}
	}
}
