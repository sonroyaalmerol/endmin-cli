package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/discovery"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

var Inventory = (Deps).inventory

var WalkImplementer = (*ImplementWorker).walk

func TestImplementerGetsEveryCodeGraphTool(t *testing.T) {
	tools := implementerTools(t.TempDir(), nil, nil)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	for _, want := range []string{ToolGetSymbols, ToolCodeSymbols, ToolCodeDefinition, ToolCodeCallers, ToolCodeCallees, ToolCodeImpact, ToolCodeDependency} {
		if !slices.Contains(names, want) {
			t.Fatalf("implementer tools = %v lack %q; every code graph tool must be offered", names, want)
		}
	}
}

func TestFeedSummaryClipsLongDetail(t *testing.T) {
	long := fmt.Sprintf("%0400d", 0)
	got := feedSummary(errors.New(long), adapter.Result{})
	if got == "failed"+": "+long {
		t.Fatalf("detail was not clipped: %d chars", len(got))
	}
	if len([]rune(got)) > 200 {
		t.Fatalf("clipped summary = %d runes", len([]rune(got)))
	}
}

func TestImplementFeedSummary(t *testing.T) {
	cases := []struct {
		name   string
		result ImplementResult
		err    error
		want   string
	}{
		{name: "done", result: ImplementResult{OK: true}, want: worker.Done},
		{name: "failed with error", err: errors.New("worker crashed"), want: "failed" + ": worker crashed"},
		{name: "cancelled", err: context.Canceled, want: worker.Killed},
		{name: "timed out", err: context.DeadlineExceeded, want: worker.Killed},
		{name: "killed", result: ImplementResult{Killed: true}, want: worker.Killed},
		{name: "not ok", result: ImplementResult{Error: "overloaded"}, want: "failed" + ": overloaded"},
		{name: "not ok without error", result: ImplementResult{}, want: "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := implementFeedSummary(tc.result, tc.err); got != tc.want {
				t.Fatalf("implementFeedSummary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDepsMountIsScopedToTheRun(t *testing.T) {
	agentDir := t.TempDir()
	store, err := workflow.Open(agentDir, Contracts())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	deps := Deps{Store: store}
	if deps.mount("") != nil {
		t.Fatal("a mount without a run id must be absent")
	}
	id := "run-abc123"
	other := "run-other1"
	for path, body := range map[string]string{
		filepath.Join(store.RunDir(id), "task.md"):         "alpha\n",
		filepath.Join(store.RunDir(other), "task.md"):      "omega\n",
		filepath.Join(store.RunDir(other), "cwd.txt"):      t.TempDir(),
		filepath.Join(store.Workspace(), "stages", "x.md"): "contract\n",
	} {
		if err := store.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mount := deps.mount(id)
	if mount == nil || mount.Prefix != store.RunDir(id) {
		t.Fatalf("mount = %+v, want the run directory %q", mount, store.RunDir(id))
	}
	data, err := fs.ReadFile(mount.FS, "task.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\n" {
		t.Fatalf("mounted task = %q", data)
	}
	for _, name := range []string{"../" + other + "/task.md", "../stages/x.md", "../../workflow-store.db"} {
		if _, err := fs.ReadFile(mount.FS, name); err == nil {
			t.Fatalf("the run mount served %q", name)
		}
	}
}

type wtRunner struct {
	result adapter.Result
	err    error
}

func (r wtRunner) Run(context.Context, string, []string, adapter.RunOpts, func(string)) (adapter.Result, error) {
	return r.result, r.err
}

func wtWrite(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wtWalk(t *testing.T, root string) []string {
	t.Helper()
	var rels []string
	if err := walkSources(context.Background(), root, func(rel string) error {
		rels = append(rels, rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(rels)
	return rels
}

func TestDiscoveryRootFallsBackWithoutGit(t *testing.T) {
	root := t.TempDir()
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := discoveryRoot(context.Background(), wtRunner{result: adapter.Result{Code: 128, Stderr: "fatal: not a git repository"}}, root); got != abs {
		t.Fatalf("discoveryRoot = %q, want %q", got, abs)
	}
	if got := discoveryRoot(context.Background(), wtRunner{err: errors.New("git missing")}, root); got != abs {
		t.Fatalf("discoveryRoot after runner error = %q, want %q", got, abs)
	}
	if got := discoveryRoot(context.Background(), nil, root); got != abs {
		t.Fatalf("discoveryRoot without a runner = %q, want %q", got, abs)
	}
}

func TestWalkSourcesSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	wtWrite(t, outside, "leak.go", "package leak\n")
	wtWrite(t, root, "real.go", "package real\n")
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "leak.go"), filepath.Join(root, "linked.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, want := wtWalk(t, root), []string{"real.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
	}
	if _, err := readSource(root, "linked.go"); err == nil {
		t.Fatal("readSource must not follow a symlink outside the root")
	}
	if _, err := readSource(root, filepath.Join("linked", "leak.go")); err == nil {
		t.Fatal("readSource must not follow a symlinked directory outside the root")
	}
}

func TestReadSourceRejectsBinaryAndOversize(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "text.go", "package text\n")
	wtWrite(t, root, "binary.go", "package x\x00\n")
	wtWrite(t, root, "big.go", strings.Repeat("x", sourceReadLimit+1))
	if data, err := readSource(root, "text.go"); err != nil || string(data) != "package text\n" {
		t.Fatalf("readSource = %q (%v)", data, err)
	}
	if _, err := readSource(root, "binary.go"); err == nil {
		t.Fatal("binary data must be rejected")
	}
	if _, err := readSource(root, "big.go"); err == nil {
		t.Fatal("oversize data must be rejected")
	}
	if _, err := readSource(root, "missing.go"); err == nil {
		t.Fatal("a missing file must be rejected")
	}
}

// TestWorkerToolsReadMemoryButNeverWriteIt guards the delegated-pass contract:
// scouts and implementers get a read-only tool set and the bounded memory slice,
// so a worker can never curate persistent memory.
func TestWorkerToolsReadMemoryButNeverWriteIt(t *testing.T) {
	agentDir := t.TempDir()
	store, err := memory.Open(t.Context(), agentDir, memory.RepoIdentity{ID: "testrepo01", CanonicalRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SetInstructions(memory.ScopeRepo, "Always run gofmt."); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRule(memory.ScopeRepo, memory.Rule{Name: "tests", Globs: []string{"**/*_test.go"}, Content: "table tests only"}); err != nil {
		t.Fatal(err)
	}

	tools := implementerTools(t.TempDir(), store, nil)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if !slices.Contains(names, memorytool.StateName) {
		t.Fatalf("implementer tools = %v, want the memory reader", names)
	}
	if slices.Contains(names, memorytool.CommitName) {
		t.Fatalf("implementer tools = %v, want no artifact commit", names)
	}
	// A nil store leaves the tool set untouched.
	for _, tool := range implementerTools(t.TempDir(), nil, nil) {
		if tool.Name == memorytool.StateName {
			t.Fatal("a pass without a store must not advertise memory tools")
		}
	}

	block := workerMemoryBlock(store, []string{"internal/endmin/store_test.go"})
	if !strings.Contains(block, "table tests only") {
		t.Fatalf("worker block = %q, want the matching rule", block)
	}
	if !strings.Contains(block, "<persistent-memory>") || len(block) > memory.BudgetWorker {
		t.Fatalf("worker block = %d bytes, want a bounded <persistent-memory> block", len(block))
	}
	if other := workerMemoryBlock(store, []string{"internal/endmin/store.go"}); strings.Contains(other, "table tests only") {
		t.Fatalf("a non-matching pass must not get the rule: %q", other)
	}
}

func TestScoutRejectsHiddenAndIgnoredPaths(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, ".git/config", "[core]\n")
	wtWrite(t, root, "node_modules/x.js", "module.exports = 1\n")
	wtWrite(t, root, ".env", "SECRET=1\n")
	wtWrite(t, root, "visible.go", "package visible\n")
	ctx := context.Background()
	if _, err := ScoutRead(ctx, root, ".git/config", 1, 1); !errors.Is(err, ErrScoutReadPath) {
		t.Fatalf("ScoutRead(.git/config) = %v", err)
	}
	for _, path := range []string{".git/config", "node_modules/x.js", ".env"} {
		if _, err := ScoutSearch(ctx, root, "SECRET", path); !errors.Is(err, ErrScoutScope) {
			t.Fatalf("ScoutSearch(%q) = %v", path, err)
		}
	}
	files, err := ScoutFiles(ctx, root, "")
	if err != nil || files != "visible.go" {
		t.Fatalf("ScoutFiles = %q (%v)", files, err)
	}
}

func TestCodeToolSpansConfirmCitations(t *testing.T) {
	evidence := map[string]bool{}
	collectSpanEvidence("internal/workflow/workflow.go:345-348 func workflow.briefHash\n"+
		"internal/workflow/types/coding/verify.go\n  L43-87 method Engine.verifyHandoff\n[1 of 1 symbols shown]\n", evidence)
	report := "`internal/workflow/workflow.go:345-348`, `internal/workflow/types/coding/verify.go:43-87`, `internal/workflow/types/coding/verify.go:60`"
	want := "`internal/workflow/workflow.go:345-348`, `internal/workflow/types/coding/verify.go:43-87`, `internal/workflow/types/coding/verify.go (line unverified)`"
	if got := VerifyCitations(report, evidence); got != want {
		t.Fatalf("VerifyCitations = %q, want %q", got, want)
	}
}

func TestScoutPathsCitationsAreVerifiedAgainstTheEvidence(t *testing.T) {
	evidence := map[string]bool{}
	collectSpanEvidence("retry.go:4-9 func retry.Run\n", evidence)
	if got := VerifyCitations("## Paths\n- retry.go:4-9 holds the loop\n- retry.go:40 holds the cache", evidence); got != "## Paths\n- retry.go:4-9 holds the loop\n- retry.go (line unverified) holds the cache" {
		t.Fatalf("VerifyCitations = %q: a line the scout read is kept, and one it did not read is marked unverified", got)
	}
}

func TestCodeDefinitionBodyRowsConfirmCitations(t *testing.T) {
	evidence := map[string]bool{}
	collectSpanEvidence("internal/workflow/workflow.go:345-348 func workflow.briefHash\n"+
		"345\tfunc briefHash() {\n"+
		"346\t\treturn \"\"\n"+
		"347\t}\n", evidence)
	report := "`internal/workflow/workflow.go:346`"
	if got := VerifyCitations(report, evidence); got != report {
		t.Fatalf("VerifyCitations = %q, want %q: a code_definition body row shows that line", got, report)
	}
}

func TestScoutSearchAcceptsCommonRelativeScopes(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "pkg/a.go", "package needle")
	wtWrite(t, root, "pkg2/b.go", "package needle")
	wtWrite(t, root, "pkg/.hidden.go", "package needle")
	wtWrite(t, root, "pkg/ignored.go", "package needle")
	wtWrite(t, root, ".gitignore", "pkg/ignored.go\n")
	for _, scope := range []string{".", "./", "pkg/", "./pkg/", "./pkg/a.go"} {
		got, err := ScoutSearch(t.Context(), root, "needle", scope)
		want := "pkg/a.go:1: package needle"
		if scope == "." || scope == "./" {
			want += "\npkg2/b.go:1: package needle"
		}
		if err != nil || got != want {
			t.Fatalf("scope=%q got=%q err=%v", scope, got, err)
		}
	}
	for _, scope := range []string{"/", "./../", "pkg//", "pkg/.hidden.go", ".git/", "./.env", "pkg/../pkg2/"} {
		if _, err := ScoutSearch(t.Context(), root, "needle", scope); err == nil {
			t.Errorf("accepted %q", scope)
		}
	}
}

func TestScoutReadHandlesLargeRangesWithoutOverflow(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "a.go", strings.Repeat("package a\n", 3000))
	got, err := ScoutRead(t.Context(), root, "a.go", 2, math.MaxInt)
	if err != nil || !strings.HasPrefix(got, "a.go:2: package a") || !strings.Contains(got, "Read again from line") {
		t.Fatalf("got %d bytes, err=%v", len(got), err)
	}
	if got, err := ScoutRead(t.Context(), root, "a.go", math.MaxInt, 100); err != nil || got != NoLinesInRange {
		t.Fatal(got, err)
	}
}

func scoutTool(t *testing.T, tools []toolloop.Tool, name string) toolloop.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("%s is not offered", name)
	return toolloop.Tool{}
}

func TestReviewerReadFileFallsBackToScoutReadRules(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "stable.go", "package stable\n")
	wtWrite(t, root, ".golangci.yml", "version: \"2\"\n")
	inputs := scoutInputs{
		files:   map[string]string{"/runs/run-x/review-diff.patch": "diff --git a/.golangci.yml b/.golangci.yml\n"},
		changed: map[string]bool{".golangci.yml": true},
	}
	evidence := map[string]bool{}
	reader := scoutTool(t, scoutTools(root, evidence, nil, inputs), toolloop.ReadFileToolName)
	source, err := reader.Run(t.Context(), json.RawMessage(`{"path":"stable.go","offset":1,"limit":1}`))
	if err != nil || source != "stable.go:1: package stable" || !evidence["stable.go:1"] {
		t.Fatalf("read_file(stable.go) = %q, %v; evidence = %v", source, err, evidence)
	}
	config, err := reader.Run(t.Context(), json.RawMessage(`{"path":".golangci.yml","offset":1,"limit":1}`))
	if err != nil || config != ".golangci.yml:1: version: \"2\"" || !evidence[".golangci.yml:1"] {
		t.Fatalf("read_file(.golangci.yml) = %q, %v; evidence = %v", config, err, evidence)
	}
}

func TestReviewerReadFileRefusesPrivateIgnoredAndOutsidePaths(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	wtWrite(t, root, ".env", "SECRET=1\n")
	wtWrite(t, root, "ignored.go", "package ignored\n")
	wtWrite(t, root, ".gitignore", "ignored.go\n")
	wtWrite(t, root, "internal/ui/storage/credentials_test.go", "package storage\n")
	wtWrite(t, outside, "outside.go", "package outside\n")
	inputs := scoutInputs{files: map[string]string{"/runs/run-x/review-diff.patch": "diff\n"}}
	reader := scoutTool(t, scoutTools(root, map[string]bool{}, nil, inputs), toolloop.ReadFileToolName)
	for _, path := range []string{".env", "ignored.go", "internal/ui/storage/credentials_test.go", filepath.Join(outside, "outside.go"), "../outside.go"} {
		if _, err := reader.Run(t.Context(), json.RawMessage(fmt.Sprintf(`{"path":%q}`, path))); !errors.Is(err, ErrScoutReadPath) {
			t.Fatalf("read_file(%q) = %v, want %v", path, err, ErrScoutReadPath)
		}
	}
}

func TestReviewerScoutSearchFindsSuppliedFileByExactPath(t *testing.T) {
	patch := "/runs/run-x/review-diff.patch"
	inputs := scoutInputs{files: map[string]string{patch: "diff --git a/a.go b/a.go\n+needle\n"}}
	evidence := map[string]bool{}
	search := scoutTool(t, scoutTools(t.TempDir(), evidence, nil, inputs), scoutSearchTool)
	out, err := search.Run(t.Context(), json.RawMessage(fmt.Sprintf(`{"pattern":"needle","path":%q}`, patch)))
	if err != nil || out != patch+":2: +needle" || !evidence[patch+":2"] {
		t.Fatalf("grep_search(%q) = %q, %v; evidence = %v", patch, out, err, evidence)
	}
}

func TestASuppliedFileIsSearchedAfreshByEveryReview(t *testing.T) {
	testkit.RequireGit(t)
	root := t.TempDir()
	testkit.Git(t, root, "init", "-q")
	testkit.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "first")
	patch := "/runs/run-x/review-diff.patch"
	seen := discovery.New()
	args := json.RawMessage(fmt.Sprintf(`{"pattern":"needle","path":%q}`, patch))
	var answers []string
	for _, content := range []string{"+needle one\n", "+needle two\n"} {
		inputs := scoutInputs{files: map[string]string{patch: content}, seen: seen}
		out, err := scoutTool(t, scoutTools(root, map[string]bool{}, nil, inputs), scoutSearchTool).Run(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, out)
	}
	if answers[1] != patch+":1: +needle two" {
		t.Fatalf("second review's search = %q; want the file it was handed, which no revision covers", answers[1])
	}
}

func TestReviewerScoutSearchDescriptionNamesSuppliedFilePaths(t *testing.T) {
	inputs := scoutInputs{files: map[string]string{"/runs/run-x/review-diff.patch": "diff\n"}}
	search := scoutTool(t, scoutTools(t.TempDir(), map[string]bool{}, nil, inputs), scoutSearchTool)
	if !strings.Contains(search.Description.String(), "exact path") {
		t.Fatalf("reviewer grep_search description = %q; want it to say a supplied review file can be searched by its exact path", search.Description)
	}
}

func TestScoutSearchDescriptionStaysRelative(t *testing.T) {
	search := scoutTool(t, scoutTools(t.TempDir(), map[string]bool{}, nil, scoutInputs{}), scoutSearchTool)
	if strings.Contains(search.Description.String(), "exact path") {
		t.Fatalf("scout grep_search description = %q; want relative source paths only", search.Description)
	}
}

func suppliedSearch(t *testing.T, matchCount int) (string, []string) {
	t.Helper()
	patch := "/runs/run-x/review-diff.patch"
	inputs := scoutInputs{files: map[string]string{patch: strings.Repeat("+needle\n", matchCount)}}
	search := scoutTool(t, scoutTools(t.TempDir(), map[string]bool{}, nil, inputs), scoutSearchTool)
	out, err := search.Run(t.Context(), json.RawMessage(fmt.Sprintf(`{"pattern":"needle","path":%q}`, patch)))
	if err != nil {
		t.Fatalf("grep_search of a supplied file = %v", err)
	}
	lines := make([]string, min(matchCount, scoutMatchLimit))
	for i := range lines {
		lines[i] = fmt.Sprintf("%s:%d: +needle", patch, i+1)
	}
	return out, lines
}

func TestReviewerScoutSearchReturnsMatchesBeyondPerFileLimit(t *testing.T) {
	out, lines := suppliedSearch(t, scoutFileMatchLimit+1)
	if want := strings.Join(lines, "\n"); out != want {
		t.Fatalf("grep_search of a supplied file with %d matches = %q; want %q with every match", scoutFileMatchLimit+1, out, want)
	}
}

func TestReviewerScoutSearchOmitsMoreNoticeAtMatchLimit(t *testing.T) {
	out, lines := suppliedSearch(t, scoutMatchLimit)
	if want := strings.Join(lines, "\n"); out != want {
		t.Fatalf("grep_search of a supplied file with %d matches = %q; want %q with no %q notice", scoutMatchLimit, out, want, ScoutMoreMatches)
	}
}

func TestReviewerScoutSearchAddsMoreNoticeBeyondMatchLimit(t *testing.T) {
	out, lines := suppliedSearch(t, scoutMatchLimit+1)
	lines = append(lines, ScoutMoreMatches)
	if want := strings.Join(lines, "\n"); out != want {
		t.Fatalf("grep_search of a supplied file with %d matches = %q; want %q", scoutMatchLimit+1, out, want)
	}
}

func TestReviewerScoutSearchRefusesUnsuppliedAbsolutePath(t *testing.T) {
	inputs := scoutInputs{files: map[string]string{"/runs/run-x/review-diff.patch": "diff\n"}}
	search := scoutTool(t, scoutTools(t.TempDir(), map[string]bool{}, nil, inputs), scoutSearchTool)
	if _, err := search.Run(t.Context(), json.RawMessage(`{"pattern":"diff","path":"/runs/run-x/other.patch"}`)); !errors.Is(err, ErrScoutScope) {
		t.Fatalf("grep_search of an unsupplied path = %v, want %v", err, ErrScoutScope)
	}
}

func TestScoutReadReportsMissingFile(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "blob.go", "package x\x00\n")
	if _, err := ScoutRead(t.Context(), root, "missing.go", 1, 1); !errors.Is(err, ErrScoutReadMissing) {
		t.Fatalf("missing file = %v, want %v", err, ErrScoutReadMissing)
	}
	if _, err := ScoutRead(t.Context(), root, "blob.go", 1, 1); !errors.Is(err, ErrScoutReadFile) {
		t.Fatalf("binary file = %v, want %v", err, ErrScoutReadFile)
	}
}

func TestScoutGitInspectRefusesPrivateFiles(t *testing.T) {
	testkit.RequireGit(t)
	root := t.TempDir()
	testkit.Git(t, root, "init", "-q")
	wtWrite(t, root, ".gitignore", "ignored.go\n")
	wtWrite(t, root, "ignored.go", "package main\n")
	wtWrite(t, root, "main.go", "package main\n")
	wtWrite(t, root, "secrets.json", "{\"token\":\"s3cret\"}\n")
	testkit.Git(t, root, "add", "-A")
	testkit.Git(t, root, "add", "-f", "ignored.go")
	testkit.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	wtWrite(t, root, "main.go", "package main\n\nfunc main() {}\n")
	wtWrite(t, root, "secrets.json", "{\"token\":\"rotated\"}\n")
	tool := scoutTool(t, scoutTools(root, map[string]bool{}, nil, scoutInputs{}), toolloop.GitInspectToolName)
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"action":"file","paths":["secrets.json"]}`)); !errors.Is(err, toolloop.ErrGitInspectPath) {
		t.Fatalf("file secrets.json = %v, want %v", err, toolloop.ErrGitInspectPath)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"action":"file","paths":["ignored.go"]}`)); !errors.Is(err, toolloop.ErrGitInspectPath) {
		t.Fatalf("file ignored.go = %v, want %v", err, toolloop.ErrGitInspectPath)
	}
	file, err := tool.Run(t.Context(), json.RawMessage(`{"action":"file","paths":["main.go"]}`))
	if err != nil || !strings.Contains(file, "package main") {
		t.Fatalf("file main.go = %q, %v", file, err)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"action":"diff","paths":["secrets.json"]}`)); !errors.Is(err, toolloop.ErrGitInspectPath) {
		t.Fatalf("diff secrets.json = %v, want %v", err, toolloop.ErrGitInspectPath)
	}
	diff, err := tool.Run(t.Context(), json.RawMessage(`{"action":"diff"}`))
	if err != nil || !strings.Contains(diff, "func main") || strings.Contains(diff, "secrets.json") {
		t.Fatalf("diff = %q, %v; want main.go only", diff, err)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"action":"show","paths":["secrets.json"]}`)); !errors.Is(err, toolloop.ErrGitInspectPath) {
		t.Fatalf("show secrets.json = %v, want %v", err, toolloop.ErrGitInspectPath)
	}
	show, err := tool.Run(t.Context(), json.RawMessage(`{"action":"show"}`))
	if err != nil || !strings.Contains(show, "main.go") || strings.Contains(show, "secrets.json") || strings.Contains(show, "ignored.go") {
		t.Fatalf("show = %q, %v; want main.go only", show, err)
	}
	showPatch, err := tool.Run(t.Context(), json.RawMessage(`{"action":"show","paths":["."]}`))
	if err != nil || !strings.Contains(showPatch, "package main") || strings.Contains(showPatch, "secrets.json") || strings.Contains(showPatch, "ignored.go") {
		t.Fatalf("show patch = %q, %v; want main.go only", showPatch, err)
	}
	tree, err := tool.Run(t.Context(), json.RawMessage(`{"action":"tree"}`))
	if err != nil || !slices.Contains(strings.Split(tree, "\n"), "main.go") || strings.Contains(tree, "secrets.json") || strings.Contains(tree, "ignored.go") {
		t.Fatalf("tree = %q, %v; want main.go only", tree, err)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"action":"tree","paths":["secrets.json"]}`)); !errors.Is(err, toolloop.ErrGitInspectPath) {
		t.Fatalf("tree secrets.json = %v, want %v", err, toolloop.ErrGitInspectPath)
	}
	status, err := tool.Run(t.Context(), json.RawMessage(`{"action":"status"}`))
	if err != nil || !strings.Contains(status, "M main.go") || strings.Contains(status, "secrets.json") {
		t.Fatalf("status = %q, %v; want main.go only", status, err)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"action":"status","paths":["secrets.json"]}`)); !errors.Is(err, toolloop.ErrGitInspectPath) {
		t.Fatalf("status secrets.json = %v, want %v", err, toolloop.ErrGitInspectPath)
	}
}

func TestScoutGitInspectRefusesNonCommitRefs(t *testing.T) {
	testkit.RequireGit(t)
	root := t.TempDir()
	testkit.Git(t, root, "init", "-q")
	wtWrite(t, root, ".gitignore", "ignored/\n")
	wtWrite(t, root, "ignored/main.go", "package ignored\n")
	wtWrite(t, root, "secrets.json", "{\"token\":\"s3cret\"}\n")
	testkit.Git(t, root, "add", "-A")
	testkit.Git(t, root, "add", "-f", "ignored/main.go")
	testkit.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	wtWrite(t, root, "ignored/main.go", "package changed\n")
	wtWrite(t, root, "secrets.json", "{\"token\":\"rotated\"}\n")
	blob := strings.TrimSpace(testkit.Git(t, root, "rev-parse", "HEAD:secrets.json"))
	tool := scoutTool(t, scoutTools(root, map[string]bool{}, nil, scoutInputs{}), toolloop.GitInspectToolName)
	for _, raw := range []string{
		`{"action":"show","ref":"HEAD:secrets.json"}`,
		`{"action":"show","ref":"` + blob + `"}`,
		`{"action":"diff","ref":"HEAD:ignored"}`,
		`{"action":"tree","ref":"` + blob + `"}`,
	} {
		if _, err := tool.Run(t.Context(), json.RawMessage(raw)); !errors.Is(err, toolloop.ErrGitInspectPath) {
			t.Fatalf("%s = %v, want %v", raw, err, toolloop.ErrGitInspectPath)
		}
	}
}

func TestScoutGitAllowIsSafeForConcurrentCalls(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, ".gitignore", "ignored.go\n")
	wtWrite(t, root, "main.go", "package main\n")
	allow := scoutGitAllow(root, scoutInputs{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_ = allow("main.go")
				_ = allow("ignored.go")
				_ = allow("pkg/nested.go")
			}
		}()
	}
	wg.Wait()
	if !allow("main.go") || allow("ignored.go") {
		t.Fatalf("allow(main.go, ignored.go) = true, false; want main.go allowed and ignored.go refused")
	}
}

func TestReviewerGitInspectAllowsChangedFiles(t *testing.T) {
	testkit.RequireGit(t)
	root := t.TempDir()
	testkit.Git(t, root, "init", "-q")
	wtWrite(t, root, "main.go", "package main\n")
	wtWrite(t, root, "config.json", "{\"mode\":\"one\"}\n")
	wtWrite(t, root, "other_secret.json", "{\"token\":\"hidden\"}\n")
	testkit.Git(t, root, "add", "-A")
	testkit.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	wtWrite(t, root, "config.json", "{\"mode\":\"two\"}\n")
	wtWrite(t, root, "other_secret.json", "{\"token\":\"hidden two\"}\n")
	inputs := scoutInputs{changed: map[string]bool{"config.json": true}}
	tool := scoutTool(t, scoutTools(root, map[string]bool{}, nil, inputs), toolloop.GitInspectToolName)
	file, err := tool.Run(t.Context(), json.RawMessage(`{"action":"file","paths":["config.json"]}`))
	if err != nil || !strings.Contains(file, "one") {
		t.Fatalf("file config.json = %q, %v; want changed-file access", file, err)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"action":"file","paths":["other_secret.json"]}`)); !errors.Is(err, toolloop.ErrGitInspectPath) {
		t.Fatalf("file other_secret.json = %v, want %v", err, toolloop.ErrGitInspectPath)
	}
	diff, err := tool.Run(t.Context(), json.RawMessage(`{"action":"diff","paths":["config.json"]}`))
	if err != nil || !strings.Contains(diff, "two") {
		t.Fatalf("diff config.json = %q, %v; want changed-file access", diff, err)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"action":"diff","paths":["other_secret.json"]}`)); !errors.Is(err, toolloop.ErrGitInspectPath) {
		t.Fatalf("diff other_secret.json = %v, want %v", err, toolloop.ErrGitInspectPath)
	}
	diffAll, err := tool.Run(t.Context(), json.RawMessage(`{"action":"diff"}`))
	if err != nil || !strings.Contains(diffAll, "config.json") || strings.Contains(diffAll, "other_secret.json") {
		t.Fatalf("diff = %q, %v; want config.json only", diffAll, err)
	}
	show, err := tool.Run(t.Context(), json.RawMessage(`{"action":"show"}`))
	if err != nil || !strings.Contains(show, "config.json") || strings.Contains(show, "other_secret.json") {
		t.Fatalf("show = %q, %v; want config.json only", show, err)
	}
	tree, err := tool.Run(t.Context(), json.RawMessage(`{"action":"tree"}`))
	if err != nil || !strings.Contains(tree, "config.json") || strings.Contains(tree, "other_secret.json") {
		t.Fatalf("tree = %q, %v; want config.json only", tree, err)
	}
	status, err := tool.Run(t.Context(), json.RawMessage(`{"action":"status"}`))
	if err != nil || !strings.Contains(status, "M config.json") || strings.Contains(status, "other_secret.json") {
		t.Fatalf("status = %q, %v; want config.json only", status, err)
	}
}

func TestAReviewReadsWhatItWasHandedAndTheFilesItsDiffChanged(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, ".golangci.yml", "version: \"2\"\n")
	wtWrite(t, root, ".env", "SECRET=1\n")
	inputs := scoutInputs{
		files:   map[string]string{"/runs/run-x/review-diff.patch": "diff --git a/.golangci.yml b/.golangci.yml\n"},
		changed: map[string]bool{".golangci.yml": true},
	}
	if got, err := scoutRead(root, "/runs/run-x/review-diff.patch", 1, 1, inputs); err != nil || !strings.Contains(got, "diff --git") {
		t.Fatalf("handed file = %q, %v", got, err)
	}
	if got, err := scoutRead(root, ".golangci.yml", 1, 1, inputs); err != nil || !strings.Contains(got, "version") {
		t.Fatalf("changed config = %q, %v", got, err)
	}
	if _, err := scoutRead(root, ".env", 1, 1, inputs); !errors.Is(err, ErrScoutReadPath) {
		t.Fatalf("unchanged hidden file = %v, want refused", err)
	}
}

func TestScoutFileToolsStayInSourceScope(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "src/a.go", "package a\n")
	writeFile(t, root, "src/b.go", "package b\n")
	writeFile(t, root, "src/.env", "private")
	tools := scoutTools(root, map[string]bool{}, nil, scoutInputs{})
	for _, tc := range []struct{ name, args, want string }{
		{"ls", "{}", "src/"},
		{"glob_files", `{"path":"src","pattern":"*.go"}`, "a.go\nb.go"},
	} {
		tool := scoutTool(t, tools, tc.name)
		got, err := tool.Run(t.Context(), json.RawMessage(tc.args))
		if err != nil || got != tc.want {
			t.Errorf("%s: %q %v", tc.name, got, err)
		}
		if _, err := tool.Run(t.Context(), json.RawMessage(`{"path":".."}`)); !errors.Is(err, ErrScoutScope) {
			t.Errorf("%s outside scope: %v", tc.name, err)
		}
	}
}
