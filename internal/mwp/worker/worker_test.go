package worker_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports/portstest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker/workertest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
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

	runner := worker.ExecRunner{}
	ctx := context.Background()
	files, err := worker.ScoutFiles(ctx, runner, repo, "")
	must(t, err)
	for _, want := range []string{"Dockerfile", "README.md", "go.mod", "internal/workflow.go"} {
		if !slices.Contains(strings.Split(files, "\n"), want) {
			t.Fatalf("scout_files missing %q: %q", want, files)
		}
	}
	for _, banned := range []string{"secret.txt", "node_modules", ".hidden.go", "binary.bin"} {
		if strings.Contains(files, banned) {
			t.Fatalf("scout_files leaked %q: %q", banned, files)
		}
	}
	if files, err = worker.ScoutFiles(ctx, runner, repo, "zzz"); err != nil || files != "No matching source paths." {
		t.Fatalf("scout_files no match = %q (%v)", files, err)
	}
	if files, err = worker.ScoutFiles(ctx, runner, filepath.Join(repo, "internal"), "workflow"); err != nil || files != "workflow.go" {
		t.Fatalf("scout_files from subdir = %q (%v)", files, err)
	}
	if _, err = worker.ScoutFiles(ctx, runner, t.TempDir(), ""); err == nil || err.Error() != "Could not list committed source paths." {
		t.Fatalf("scout_files outside git = %v", err)
	}

	matches, err := worker.ScoutSearch(ctx, runner, repo, "func F", "")
	must(t, err)
	if matches != "internal/workflow.go:3:func F() {}" {
		t.Fatalf("scout_search = %q", matches)
	}
	if matches, err = worker.ScoutSearch(ctx, runner, repo, "F", "internal"); err != nil || matches != "internal/workflow.go:3:func F() {}" {
		t.Fatalf("scoped scout_search = %q (%v)", matches, err)
	}
	if matches, err = worker.ScoutSearch(ctx, runner, repo, "readme", "README.md"); err != nil || matches != "README.md:1:# readme" {
		t.Fatalf("file scout_search = %q (%v)", matches, err)
	}
	if matches, err = worker.ScoutSearch(ctx, runner, repo, "nothing-here-xyz", ""); err != nil || matches != "No matching source lines." {
		t.Fatalf("scout_search no match = %q (%v)", matches, err)
	}
	if matches, err = worker.ScoutSearch(ctx, runner, repo, "token", ""); err != nil || matches != "No matching source lines." {
		t.Fatalf("scout_search skips private files = %q (%v)", matches, err)
	}
	if _, err = worker.ScoutSearch(ctx, runner, repo, "x", "../etc"); err == nil || err.Error() != "Use a repository-relative source scope." {
		t.Fatalf("scout_search scope = %v", err)
	}
	if _, err = worker.ScoutSearch(ctx, runner, repo, "x", ".git"); err == nil || err.Error() != "Use a repository-relative source scope." {
		t.Fatalf("scout_search hidden scope = %v", err)
	}
	if _, err = worker.ScoutSearch(ctx, runner, repo, "x", "a//b"); err == nil || err.Error() != "Use a repository-relative source scope." {
		t.Fatalf("scout_search empty part = %v", err)
	}

	excerpt, err := worker.ScoutRead(ctx, runner, repo, "internal/workflow.go", 3, 1)
	must(t, err)
	if excerpt != "internal/workflow.go:3: func F() {}" {
		t.Fatalf("scout_read = %q", excerpt)
	}
	excerpt, err = worker.ScoutRead(ctx, runner, repo, "internal/workflow.go", 0, 0)
	must(t, err)
	if excerpt != "internal/workflow.go:1: package x\ninternal/workflow.go:2: \ninternal/workflow.go:3: func F() {}\ninternal/workflow.go:4: " {
		t.Fatalf("scout_read defaults = %q", excerpt)
	}
	if excerpt, err = worker.ScoutRead(ctx, runner, repo, "internal/workflow.go", 99, 5); err != nil || excerpt != "No lines in that range." {
		t.Fatalf("scout_read out of range = %q (%v)", excerpt, err)
	}
	if _, err = worker.ScoutRead(ctx, runner, repo, ".git/config", 1, 1); err == nil || err.Error() != "Only repository-relative committed source paths are allowed." {
		t.Fatalf("scout_read guard = %v", err)
	}
	if _, err = worker.ScoutRead(ctx, runner, repo, "missing.go", 1, 1); err == nil || err.Error() != "Could not read a committed text source file at that path." {
		t.Fatalf("scout_read missing = %v", err)
	}
	if _, err = worker.ScoutRead(ctx, runner, repo, "blob.go", 1, 1); err == nil || err.Error() != "Could not read a committed text source file at that path." {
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
		note, err := worker.ReadChangeNote(path)
		if tc.wantErr {
			expectError(t, err, "The implementation handoff must contain 1–4096 bytes.")
			continue
		}
		must(t, err)
		if len(note) != tc.size {
			t.Fatalf("note length = %d, want %d", len(note), tc.size)
		}
	}
	if _, err := worker.ReadChangeNote(filepath.Join(dir, "missing.md")); err == nil {
		t.Fatalf("missing note must fail")
	}
}

func TestScoutArgvAndProviderExtension(t *testing.T) {
	agentDir := t.TempDir()
	runner := &workertest.Runner{}
	runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "git" {
			return workertest.OK("/repo\n"), nil
		}
		return workertest.OK(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"retry.go:4 ok"}]}}` + "\n" + `{"type":"tool_execution_end","toolName":"scout_read","result":{"content":[{"type":"text","text":"retry.go:4: x"}]}}`), nil
	}
	cfg := worker.Config{PiBinary: "/opt/pi", ScoutExtension: "/ext/scout.ts", OllamaExtension: "/ext/ollama.ts"}
	result, err := worker.RunScout(context.Background(), runner, cfg, agentDir, "ollama-cloud/mimo-v2.6-flash", "task", "/repo", "", nil, nil)
	must(t, err)
	if result.Code != 0 || result.Stdout != "retry.go:4 ok" {
		t.Fatalf("result = %+v", result)
	}
	call, _ := runner.Last()
	idx := slices.Index(call.Args, "--extension")
	if call.Name != "/opt/pi" || call.Args[idx+1] != "/ext/ollama.ts" || call.Args[idx+3] != "/ext/scout.ts" || slices.Index(call.Args, "--no-extensions") != idx-1 {
		t.Fatalf("argv = %q", call.Args)
	}
	if !worker.SourcePath("x.ts") {
		t.Fatalf("sanity")
	}

	runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "git" {
			return workertest.OK("/repo\n"), nil
		}
		return workertest.OK(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"retry.go:40 bad"}]}}` + "\n" + `{"type":"tool_execution_end","toolName":"scout_read","isError":true,"result":{"content":[{"type":"text","text":"retry.go:40: x"}]}}`), nil
	}
	result, err = worker.RunScout(context.Background(), runner, cfg, agentDir, "zai/glm-5.3-flash", "task", "/repo", reviewDiff, nil, nil)
	must(t, err)
	if result.Code != 0 || result.Stdout != "retry.go (line unverified) bad" {
		t.Fatalf("result = %+v", result)
	}

	runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "git" {
			return workertest.OK("/repo\n"), nil
		}
		return workertest.OK(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"boom"}}`), nil
	}
	result, err = worker.RunScout(context.Background(), runner, cfg, agentDir, "zai/glm-5.3-flash", "task", "/repo", "", nil, nil)
	must(t, err)
	if result.Code != 1 || result.Stdout != "" || result.Stderr != "boom" {
		t.Fatalf("error result = %+v", result)
	}
	runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "git" {
			return workertest.OK("/repo\n"), nil
		}
		return worker.Result{Code: 2, Stderr: "raw"}, nil
	}
	result, err = worker.RunScout(context.Background(), runner, cfg, agentDir, "zai/glm-5.3-flash", "task", "/repo", "", nil, nil)
	must(t, err)
	if result.Code != 2 || result.Stderr != "raw" {
		t.Fatalf("nonzero result = %+v", result)
	}
	runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "git" {
			return workertest.OK(""), nil
		}
		return worker.Result{}, nil
	}
	_, err = worker.RunScout(context.Background(), runner, cfg, agentDir, "zai/glm-5.3-flash", "task", "/repo", "", nil, nil)
	expectError(t, err, "MWP discovery requires a Git repository with committed source.")
}

func TestPiAgentDirOverride(t *testing.T) {
	const scoutReply = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"scout ok"}]}}` + "\n"
	const implementReply = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done."}]}}`
	cases := []struct {
		name string
		cfg  func(piDir string) worker.Config
		want string
	}{
		{"override", func(piDir string) worker.Config { return worker.Config{PiAgentDir: piDir} }, "pi"},
		{"fallback", func(string) worker.Config { return worker.Config{} }, "agent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agentDir := t.TempDir()
			piDir := t.TempDir()
			for _, dir := range []string{agentDir, piDir} {
				write(t, filepath.Join(dir, "auth.json"), "{}")
			}
			source := map[string]string{"pi": piDir, "agent": agentDir}[tc.want]
			scoutExt := filepath.Join(source, "extensions", "agy-worker", "scout.ts")
			ollamaExt := filepath.Join(source, "git", "github.com", "fgrehm", "pi-ollama-cloud", "index.ts")
			authLink := filepath.Join(source, "auth.json")
			models := filepath.Join(source, "models.json")
			if tc.name == "override" {
				write(t, models, "{}")
			}
			cfg := tc.cfg(piDir)
			runner := &workertest.Runner{}
			runner.Handler = func(call workertest.Call) (worker.Result, error) {
				if call.Name == "git" {
					return workertest.OK("/repo\n"), nil
				}
				link, err := os.Readlink(filepath.Join(call.Args[1], "auth.json"))
				if err != nil {
					return worker.Result{}, err
				}
				if link != authLink {
					return worker.Result{}, errors.New("auth link: " + link)
				}
				path := filepath.Join(call.Args[1], "models.json")
				if tc.name == "override" {
					link, err := os.Readlink(path)
					if err != nil || link != models {
						t.Fatalf("models link = %q, %v; want %q", link, err, models)
					}
				} else if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("unexpected models link: %v", err)
				}
				return workertest.OK(scoutReply), nil
			}
			result, err := worker.RunScout(context.Background(), runner, cfg, agentDir, "ollama-cloud/mimo-v2.6-flash", "task", "/repo", "", nil, nil)
			must(t, err)
			if result.Code != 0 || result.Stdout != "scout ok" {
				t.Fatalf("scout result = %+v", result)
			}
			call, _ := runner.Last()
			idx := slices.Index(call.Args, "--extension")
			if idx < 0 || call.Args[idx+1] != ollamaExt || call.Args[idx+3] != scoutExt {
				t.Fatalf("scout argv = %q, want extensions %q and %q", call.Args, ollamaExt, scoutExt)
			}
			runner.Handler = func(call workertest.Call) (worker.Result, error) {
				link, err := os.Readlink(filepath.Join(call.Args[1], "auth.json"))
				if err != nil {
					return worker.Result{}, err
				}
				if link != authLink {
					return worker.Result{}, errors.New("auth link: " + link)
				}
				return workertest.OK(implementReply), nil
			}
			impl, err := worker.RunImplementer(context.Background(), runner, cfg, agentDir, "ollama-cloud/kimi-k2.7-code", "prompt", "/cwd", nil)
			must(t, err)
			if !impl.OK || impl.Text != "Done." {
				t.Fatalf("implementer result = %+v", impl)
			}
			call, _ = runner.Last()
			idx = slices.Index(call.Args, "--extension")
			if idx < 0 || call.Args[idx+1] != ollamaExt || !slices.Contains(call.Args, "--no-extensions") {
				t.Fatalf("implementer argv = %q, want extension %q", call.Args, ollamaExt)
			}
		})
	}
}

func TestPiWorkerLimits(t *testing.T) {
	const model = "provider/model"
	dir := t.TempDir()
	cfg := worker.Config{Models: modelconfig.Config{MaxTokens: map[string]int{model: 4096}}}
	limits := filepath.Join(dir, "extensions", "snry-mwp-pi", "limits.ts")
	runner := &workertest.Runner{}
	for _, installed := range []bool{false, true} {
		if installed {
			write(t, limits, "")
		}
		runner.Handler = func(call workertest.Call) (worker.Result, error) {
			if call.Name == "git" {
				return workertest.OK(dir), nil
			}
			i := slices.Index(call.Args, limits)
			wantEnv := []string{}
			if slices.Contains(call.Args, worker.ScoutTools) {
				wantEnv = []string{worker.TargetsAgentDirEnv + "=" + dir}
			}
			if installed {
				wantEnv = append([]string{"SNRY_MWP_MAX_TOKENS=4096"}, wantEnv...)
			}
			if installed && (i < 1 || call.Args[i-1] != "--extension") || !installed && i >= 0 || !slices.Equal(call.Opts.Env, wantEnv) {
				t.Fatalf("installed=%v: argv=%q env=%q", installed, call.Args, call.Opts.Env)
			}
			return workertest.OK(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"ok"}]}}`), nil
		}
		_, err := worker.RunScout(context.Background(), runner, cfg, dir, model, "task", dir, "", nil, nil)
		must(t, err)
		_, err = worker.RunImplementer(context.Background(), runner, cfg, dir, model, "task", dir, nil)
		must(t, err)
	}
}

func TestRunImplementerArgv(t *testing.T) {
	agentDir := t.TempDir()
	write(t, filepath.Join(agentDir, "auth.json"), "{}")
	runner := &workertest.Runner{}
	runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "pi" {
			settings, err := os.ReadFile(filepath.Join(call.Args[1], "settings.json"))
			if err != nil {
				return worker.Result{}, err
			}
			if string(settings) != `{"retry":{"enabled":false,"provider":{"maxRetries":0}},"cacheWarming":"off"}` {
				return worker.Result{}, errors.New("settings: " + string(settings))
			}
			link, err := os.Readlink(filepath.Join(call.Args[1], "auth.json"))
			if err != nil || link != filepath.Join(agentDir, "auth.json") {
				return worker.Result{}, errors.New("auth link: " + link)
			}
		}
		return workertest.OK(`{"type":"tool_execution_start","toolName":"edit","args":{"path":"a.go"}}` + "\n" + `{"type":"tool_execution_end","toolName":"edit","isError":true,"result":{"content":[{"type":"text","text":"no"}]}}` + "\n" + `{"type":"tool_execution_end","toolName":"write","result":{"content":[]}}` + "\n" + `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"  Done.\n"}]}}`), nil
	}
	var feed *worker.Feed
	feed = worker.CreateFeed(nil, worker.NewWidgets(), "Implementer x", filepath.Join(t.TempDir(), "implement-1.log"), nil)
	result, err := worker.RunImplementer(context.Background(), runner, worker.Config{}, agentDir, "ollama-cloud/kimi-k2.7-code", "prompt", "/cwd", feed)
	feed.Finish("done")
	must(t, err)
	if !result.OK || result.Edits != 1 || result.Text != "Done." || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}
	call, _ := runner.Last()
	want := []string{"--agent-dir", call.Args[1], "--no-approve", "--no-extensions", "--extension", filepath.Join(agentDir, "git", "github.com", "fgrehm", "pi-ollama-cloud", "index.ts"), "--no-mcp", "--no-skills", "--no-prompt-templates", "--no-session", "--tools", "read,bash,edit,write", "--model", "ollama-cloud/kimi-k2.7-code", "--thinking", "medium", "--mode", "json", "--print", "prompt"}
	if !slices.Equal(call.Args, want) {
		t.Fatalf("argv = %q", call.Args)
	}
	if !reflect.DeepEqual(call.Opts, worker.RunOpts{Cwd: "/cwd", Timeout: 40 * time.Minute, MaxBuffer: 64 * 1024 * 1024}) {
		t.Fatalf("opts = %+v", call.Opts)
	}
	if _, err := os.Stat(call.Args[1]); !os.IsNotExist(err) {
		t.Fatalf("implementer config dir %s must be removed", call.Args[1])
	}
	logText, err := os.ReadFile(feed.Path())
	must(t, err)
	if !strings.Contains(string(logText), "→ edit a.go\n") || !strings.Contains(string(logText), "✗ edit failed: no\n") || !strings.HasSuffix(string(logText), "s): done\n") {
		t.Fatalf("log = %q", logText)
	}

	runner.Handler = func(call workertest.Call) (worker.Result, error) {
		return workertest.OK(`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"write_file"}}` + "\n" + `{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"view_file"}}` + "\n" + `{"event":"result","result":{"status":"ERROR","short_error":"print timeout"}}`), nil
	}
	feed = worker.CreateFeed(nil, worker.NewWidgets(), "Implementer y", filepath.Join(t.TempDir(), "implement-2.log"), nil)
	result, err = worker.RunImplementer(context.Background(), runner, worker.Config{}, agentDir, "antigravity/gemini-4-carbon-medium", "prompt", "/cwd", feed)
	feed.Finish("done")
	must(t, err)
	if result.OK || result.Edits != 1 || result.Error != "print timeout" {
		t.Fatalf("agy failure = %+v", result)
	}
	call, _ = runner.Last()
	want = []string{"--model", "gemini-4-carbon-medium", "--dangerously-skip-permissions", "--output-format", "stream-json", "--print-timeout", "2400s", "--print", "prompt"}
	if !slices.Equal(call.Args, want) || !reflect.DeepEqual(call.Opts, worker.RunOpts{Cwd: "/cwd", Timeout: 2410 * time.Second, MaxBuffer: 64 * 1024 * 1024}) {
		t.Fatalf("agy argv = %q opts = %+v", call.Args, call.Opts)
	}

	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return worker.Result{Code: 0, Killed: true}, nil
	}
	result, err = worker.RunImplementer(context.Background(), runner, worker.Config{}, agentDir, "zai/glm-5.4", "prompt", "/cwd", nil)
	must(t, err)
	if result.OK || result.Error != "Implementation worker timed out." {
		t.Fatalf("killed = %+v", result)
	}
	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return worker.Result{Code: 1, Stderr: "some " + strings.Repeat("e", 2000)}, nil
	}
	result, err = worker.RunImplementer(context.Background(), runner, worker.Config{}, agentDir, "zai/glm-5.4", "prompt", "/cwd", nil)
	must(t, err)
	if result.OK || len([]rune(result.Error)) != 1500 || !strings.HasSuffix(result.Error, "eeee") {
		t.Fatalf("stderr tail = %q", result.Error)
	}
}

func TestImplementWorker(t *testing.T) {
	e := newEnv(t)
	store := workflow.New(e.agentDir)
	ctx := context.Background()
	run := store.RunDir("run-impl1")
	write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(t, filepath.Join(run, "task.md"), "Fix retry\n")
	write(t, filepath.Join(run, "03_plan", "output", "plan.md"), "1. edit retry.go\n")

	_, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "do it"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "implement_worker runs only inside the Execute stage of a workflow.")
	e.fake.SetCwd(t.TempDir())
	_, err = e.impl.Execute(ctx, worker.ImplementParams{Prompt: "do it", RunID: "run-impl1"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "This run belongs to a different working directory.")
	e.fake.SetCwd(e.repo)

	e.set(func() {
		e.geminiRemaining = 0
		e.zaiUsed = 100
		e.ollamaRemaining = 0
		e.goLimited = true
	})
	blocked, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-impl1"}, nil)
	must(t, err)
	if !blocked.IsError || !slices.Equal(e.runner.Names(), []string{"agy"}) {
		t.Fatalf("blocked = %+v calls = %v", blocked, e.runner.Names())
	}
	notes, _ := blocked.Details["notes"].([]string)
	if !strings.HasPrefix(blocked.Text, "No implementation model has quota right now (antigravity/gemini-4-carbon-medium: 0% Gemini quota remaining; zai/glm-5.4: 0% included headroom; ollama-cloud/kimi-k2.7-code: 0% included headroom; opencode-go/deepseek-v4.1-flash: 0% included headroom). End Execute with outcome blocked and record this; do not edit code yourself.") || len(notes) != 4 {
		t.Fatalf("blocked text = %q notes = %v", blocked.Text, notes)
	}

	e.set(func() {
		e.geminiRemaining = 0.8
		e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done."}]}}`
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
	logIdx := strings.Index(done.Text, "; activity log: ")
	if logIdx < 0 || !strings.HasPrefix(done.Text, "Implementation by antigravity/gemini-4-carbon-medium (0 edits). Report: "+artifact) {
		t.Fatalf("done text = %q", done.Text)
	}
	logPath := done.Text[logIdx+len("; activity log: "):]
	if newline := strings.Index(logPath, "\n"); newline < 0 {
		t.Fatalf("log path = %q", logPath)
	} else {
		logPath = logPath[:newline]
	}
	if !strings.HasPrefix(logPath, filepath.Join(run, "04_execute", "output", "implement-")) || !strings.HasSuffix(logPath, ".log") || !strings.HasSuffix(done.Text, "\n\nNo actionable findings.\n\nWorking tree:\nM retry.go\n\nVerify before finishing: inspect the diff and run the plan's checks.") {
		t.Fatalf("done text = %q", done.Text)
	}
	content, err := os.ReadFile(artifact)
	must(t, err)
	if string(content) != "Model: antigravity/gemini-4-carbon-medium\n\nNo actionable findings.\n\nWorking tree:\nM retry.go\n" {
		t.Fatalf("artifact = %q", content)
	}
	if !workflow.New(e.agentDir).HasWorkerReceipt(e.fake, "run-impl1", "implement") {
		t.Fatalf("implement receipt missing")
	}
	last, _ := e.runner.Last()
	if !slices.Equal(last.Args, []string{"status", "--short"}) || last.Opts.Timeout != 5*time.Second || last.Opts.MaxBuffer != 64*1024 || last.Opts.Cwd != e.repo {
		t.Fatalf("status call = %+v", last)
	}
	if names := e.runner.Names(); !slices.Equal(names, []string{"agy", "agy", "git"}) {
		t.Fatalf("commands = %v", names)
	}
	agyCall := e.runner.Calls()[1]
	if !slices.Equal(agyCall.Args, []string{"--model", "gemini-4-carbon-medium", "--dangerously-skip-permissions", "--output-format", "stream-json", "--print-timeout", "2400s", "--print", e.prompt("Fix retry", "1. edit retry.go", "Only step 1")}) {
		t.Fatalf("agy argv = %q", agyCall.Args)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("activity log missing: %v", err)
	}
	if lastWidgetLines(e) != nil {
		t.Fatalf("widget must clear: %q", lastWidgetLines(e))
	}

	e.set(func() {
		e.geminiRemaining = 0
		e.zaiUsed = 50
		e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","content":[{"type":"text","text":"partial"}]}}`
	})
	e.runner.Reset()
	failed, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-impl1"}, nil)
	must(t, err)
	if !failed.IsError || failed.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("failed = %+v", failed)
	}
	if names := e.runner.Names(); !slices.Equal(names, []string{"agy", "pi", "git"}) {
		t.Fatalf("commands = %v", names)
	}
	piCall := e.runner.Calls()[1]
	if piCall.Name != "pi" || !slices.Contains(piCall.Args, "zai/glm-5.4") || slices.Contains(piCall.Args, "pi-ollama-cloud") || piCall.Args[len(piCall.Args)-1] != e.prompt("Fix retry", "1. edit retry.go", "Only step 1") {
		t.Fatalf("pi argv = %q", piCall.Args)
	}
	wantFailed := "zai/glm-5.4 did not finish: Implementation worker did not finish. Activity log: " + failed.Text[strings.Index(failed.Text, "Activity log: ")+len("Activity log: "):]
	if !strings.HasPrefix(failed.Text, wantFailed) || !strings.HasSuffix(failed.Text, "\n\nWorking tree:\nM retry.go") {
		t.Fatalf("failed text = %q", failed.Text)
	}

	e.set(func() {
		e.zaiUsed = 100
		e.ollamaRemaining = 50
		e.goLimited = true
	})
	e.runner.Reset()
	skipped, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-impl1"}, nil)
	must(t, err)
	if !skipped.IsError || skipped.Details["model"] != "ollama-cloud/kimi-k2.7-code" {
		t.Fatalf("skipped = %+v", skipped)
	}
	piCall = e.runner.Calls()[1]
	if !slices.Contains(piCall.Args, filepath.Join(e.agentDir, "git", "github.com", "fgrehm", "pi-ollama-cloud", "index.ts")) {
		t.Fatalf("ollama extension expected: %q", piCall.Args)
	}
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(""), nil
		}
		if call.Name == "pi" {
			return worker.Result{Code: 1, Stderr: "HTTP 429 quota exceeded"}, nil
		}
		return e.exec(call)
	}
	quotaFailed, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-impl1"}, nil)
	must(t, err)
	if !quotaFailed.IsError || !strings.HasPrefix(quotaFailed.Text, "ollama-cloud/kimi-k2.7-code did not finish: HTTP 429 quota exceeded Its provider is skipped for later passes, so calling again uses the next model in the chain. Activity log: ") || !strings.HasSuffix(quotaFailed.Text, "\n\nWorking tree:\n(no working-tree changes)") {
		t.Fatalf("quota failed text = %q", quotaFailed.Text)
	}
	e.set(func() {
		e.ollamaRemaining = 50
		e.goLimited = false
	})
	e.runner.Reset()
	next, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-impl1"}, nil)
	must(t, err)
	if next.Details["model"] != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("skipped provider must fall through: %+v", next)
	}
}

func prepareImplementRun(e *env, id string) string {
	e.t.Helper()
	run := workflow.New(e.agentDir).RunDir(id)
	write(e.t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(e.t, filepath.Join(run, "task.md"), "Fix retry\n")
	return run
}

func zeroImplementerBackoff(t *testing.T) {
	t.Helper()
	previous := slices.Clone(*worker.ImplementerOverloadBackoff)
	*worker.ImplementerOverloadBackoff = []time.Duration{0, 0}
	t.Cleanup(func() {
		*worker.ImplementerOverloadBackoff = previous
	})
}

func TestImplementWorkerRetriesOverload(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-ovr001")
	zeroImplementerBackoff(t)
	e.set(func() { e.geminiRemaining = 0 })
	piCalls := 0
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "pi" {
			piCalls++
			if piCalls < 3 {
				return worker.Result{Code: 1, Stderr: "HTTP 503 service unavailable"}, nil
			}
			return workertest.OK(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done after retries."}]}}`), nil
		}
		if call.Name == "git" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	result, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "retry", RunID: "run-ovr001"}, nil)
	must(t, err)
	if result.IsError || result.Details["model"] != "zai/glm-5.4" || piCalls != 3 {
		t.Fatalf("result = %+v, pi calls = %d", result, piCalls)
	}
	text := result.Text
	_, after, ok := strings.Cut(text, "; activity log: ")
	if !ok {
		t.Fatalf("activity log missing from %q", text)
	}
	path := after
	if end := strings.IndexByte(path, '\n'); end >= 0 {
		path = path[:end]
	}
	content, err := os.ReadFile(path)
	must(t, err)
	if count := strings.Count(string(content), "is overloaded; retrying in 0s"); count != 2 {
		t.Fatalf("retry notes = %d, log = %q", count, content)
	}
}

func TestImplementWorkerRejectedModelFallsThrough(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-rej001")
	e.set(func() { e.geminiRemaining = 0 })
	var models []string
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "pi" {
			model := call.Args[slices.Index(call.Args, "--model")+1]
			models = append(models, model)
			if model == "zai/glm-5.4" {
				return worker.Result{Code: 1, Stderr: "HTTP 400 invalid params: model does not support max tokens"}, nil
			}
			return workertest.OK(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Fallback done."}]}}`), nil
		}
		if call.Name == "git" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	params := worker.ImplementParams{Prompt: "use a fallback", RunID: "run-rej001"}
	result, err := e.impl.Execute(context.Background(), params, nil)
	must(t, err)
	want := []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"}
	if result.IsError || result.Details["model"] != want[1] || !slices.Equal(models, want) {
		t.Fatalf("result = %+v, models = %q", result, models)
	}
	e.impl.ClearSkipped()
	models = nil
	result, err = e.impl.Execute(context.Background(), params, nil)
	must(t, err)
	if result.IsError || !slices.Equal(models, want) {
		t.Fatalf("ClearSkipped result = %+v, models = %q", result, models)
	}
}

func TestImplementWorkerPersistentOverloadListsFailures(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-all001")
	zeroImplementerBackoff(t)
	cfg := testPrefs()
	cfg.Implementers = []string{"zai/glm-5.4", "opencode-go/deepseek-v4.1-flash"}
	e.impl = worker.NewImplementWorker(e.deps(cfg, nil, nil))
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "pi" {
			return worker.Result{Code: 1, Stderr: "HTTP 529: provider at capacity"}, nil
		}
		if call.Name == "git" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	result, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "try all", RunID: "run-all001"}, nil)
	must(t, err)
	if !result.IsError || !strings.Contains(result.Text, "zai/glm-5.4: HTTP 529: provider at capacity") || !strings.Contains(result.Text, "opencode-go/deepseek-v4.1-flash: HTTP 529: provider at capacity") {
		t.Fatalf("failure summary = %q", result.Text)
	}
}

func TestImplementWorkerQuotaErrorSkipsProviderWithoutRetry(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-quo001")
	zeroImplementerBackoff(t)
	cfg := testPrefs()
	cfg.Implementers = []string{"zai/glm-5.4", "zai/glm-5.3-flash"}
	e.impl = worker.NewImplementWorker(e.deps(cfg, nil, nil))
	var models []string
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "pi" {
			models = append(models, call.Args[slices.Index(call.Args, "--model")+1])
			return worker.Result{Code: 1, Stderr: "429 rate limit exceeded: server capacity overloaded"}, nil
		}
		if call.Name == "git" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	result, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "quota", RunID: "run-quo001"}, nil)
	must(t, err)
	if !result.IsError || !slices.Equal(models, []string{"zai/glm-5.4"}) {
		t.Fatalf("result = %+v, models = %q", result, models)
	}
	if skipped := worker.SkipSet(e.impl); len(skipped) != 1 || !skipped["zai"] {
		t.Fatalf("skipped providers = %v, want only zai", skipped)
	}
	if skipped := worker.ModelSkipSet(e.impl); len(skipped) != 0 {
		t.Fatalf("skipped models = %v, want none", skipped)
	}
	if !strings.HasPrefix(result.Text, "zai/glm-5.4 did not finish: 429 rate limit exceeded: server capacity overloaded"+worker.ProviderSkippedNote+" Activity log: ") {
		t.Fatalf("text = %q", result.Text)
	}
	logs, err := filepath.Glob(filepath.Join(e.agentDir, "workflows", "mwp", "runs", "run-quo001", "04_execute", "output", "implement-*.log"))
	must(t, err)
	for _, log := range logs {
		feed, err := os.ReadFile(log)
		must(t, err)
		if strings.Contains(string(feed), "is overloaded; retrying") {
			t.Fatalf("quota failure must not log overload retries: %q", feed)
		}
	}
}

func TestImplementWorkerOverloadRetriesThenFallsBack(t *testing.T) {
	e := newEnv(t)
	prepareImplementRun(e, "run-ovr002")
	zeroImplementerBackoff(t)
	cfg := testPrefs()
	cfg.Implementers = []string{"zai/glm-5.4", "zai/glm-5.3-flash"}
	e.impl = worker.NewImplementWorker(e.deps(cfg, nil, nil))
	var models []string
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "pi" {
			model := call.Args[slices.Index(call.Args, "--model")+1]
			models = append(models, model)
			if model == "zai/glm-5.4" {
				return worker.Result{Code: 1, Stderr: "503 service unavailable"}, nil
			}
			return workertest.OK(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Fallback done."}]}}`), nil
		}
		if call.Name == "git" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	result, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "overload", RunID: "run-ovr002"}, nil)
	must(t, err)
	want := []string{"zai/glm-5.4", "zai/glm-5.4", "zai/glm-5.4", "zai/glm-5.3-flash"}
	if result.IsError || result.Details["model"] != "zai/glm-5.3-flash" || !slices.Equal(models, want) {
		t.Fatalf("result = %+v, models = %q", result, models)
	}
	if skipped := worker.ModelSkipSet(e.impl); len(skipped) != 1 || !skipped["zai/glm-5.4"] {
		t.Fatalf("skipped models = %v, want only zai/glm-5.4", skipped)
	}
	if skipped := worker.SkipSet(e.impl); len(skipped) != 0 {
		t.Fatalf("skipped providers = %v, want none", skipped)
	}
}

func TestWorkerInventoryExcludesProviders(t *testing.T) {
	e := newEnv(t)
	keys := append(slices.Clone(testPiInventory()), "cloudflare-workers-ai/@cf/cloudflare/clef-flash")
	e.fake.AvailableFn = listModels(keys...)
	cfg := testPrefs()
	cfg.ExcludeProviders = []string{"cloudflare-workers-ai", modelconfig.AntigravityProvider}
	inv := worker.Inventory(e.deps(cfg, nil, nil), context.Background())
	for _, key := range inv.PiKeys() {
		if strings.HasPrefix(key, "cloudflare-workers-ai/") {
			t.Fatalf("excluded Pi model listed: %q", key)
		}
	}
	if len(inv.AgyKeys()) != 0 || !slices.Contains(inv.PiKeys(), "zai/glm-5.4") {
		t.Fatalf("inventory Pi = %q, agy = %q", inv.PiKeys(), inv.AgyKeys())
	}
}

func (e *env) prompt(task, plan, instructions string) string {
	return "You are the implementation worker for an autonomous coding workflow. An orchestrator reviews your result.\n\nImplement the plan in this repository: edit files, then run the plan's checks and fix failures you caused. Follow the repository's conventions. Do not commit, push, or switch branches unless the task says so. Do not touch unrelated files or revert changes you did not make.\n\nTask:\n" + task + "\n\nPlan:\n" + plan + "\n\nOrchestrator instructions (these take precedence for this pass):\n" + instructions + "\n\nMake the changes directly: do not write a plan document, ask for approval, or start subagents, background tasks, or timers.\n\nFinish with a concise report (at most 400 words): files changed, checks run with results, deviations from the plan and why, and anything unfinished or uncertain. Do not claim checks you did not run."
}

func TestImplementWorkerMissingFiles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "x", RunID: "run-none1"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "no such file or directory")
	write(t, filepath.Join(e.agentDir, "workflows", "mwp", "runs", "run-none1", "cwd.txt"), e.repo)
	_, err = e.impl.Execute(ctx, worker.ImplementParams{Prompt: "x", RunID: "run-none1"}, nil)
	expectResultError(t, worker.ToolResult{}, err, "no such file or directory")
}

func TestBrowseLogsEmpty(t *testing.T) {
	e := newEnv(t)
	must(t, e.agy.BrowseLogs(context.Background()))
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
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("log mode: %v %v", info, err)
	}
	if dirInfo, err := os.Stat(filepath.Dir(path)); err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("log dir mode: %v %v", dirInfo, err)
	}
	if len(updates) != 2 || updates[0] != "Scout m · 0s · 0 steps\nlog: "+path || updates[1] != "Scout m · 0s · 3 steps\nfirst line\nsecond line   with   spaces\n\nlog: "+path {
		t.Fatalf("updates = %q", updates)
	}
	if len(ui.widgets) != 3 || ui.widgets[0].Key != "mwp-workers" || len(ui.widgets[1].Lines) != 4 || ui.widgets[1].Lines[0] != "⚙ Scout m · 0s · 3 steps" || ui.widgets[1].Lines[3] != "   " || ui.widgets[2].Lines != nil {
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
	runner := worker.ExecRunner{Env: []string{"SNRY_TEST_VALUE=from-env"}}
	result, err := runner.Run(context.Background(), "sh", []string{"-c", "printf %s \"$SNRY_TEST_VALUE\""}, worker.RunOpts{}, nil)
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
	if label := worker.LogLabel("/agent/workflows/mwp/runs/run-abc123/04_execute/output/review-1.log", []byte("# Reviewer x\n# started\n"), time.Date(2026, 12, 6, 15, 4, 5, 0, time.UTC)); label != "3:04:05 PM ● running Reviewer x — run-abc123/04_execute/output/review-1.log" {
		t.Fatalf("label = %q", label)
	}
	if label := worker.LogLabel("/agent/workflows/mwp/logs/x-scout.log", []byte("# Scout y\n# finished\n"), time.Time{}); label != "12:00:00 AM Scout y — x-scout.log" {
		t.Fatalf("label = %q", label)
	}
}
