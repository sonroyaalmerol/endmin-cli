package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

func readStream(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "go-test-fail.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGoTestJSONFrames(t *testing.T) {
	frames := projectcheck.ParseFrames(readStream(t), "/workspace")
	want := []checks.Frame{
		{File: "a_test.go", Line: 12, Test: "TestFail"},
		{File: "internal/a/a.go", Line: 40, Test: "TestFail"},
	}
	if len(frames) != len(want) || !slices.Equal(frames, want) {
		t.Fatalf("frames = %+v, want %+v", frames, want)
	}
}

func TestParseTraceFrames(t *testing.T) {
	stream := `row: 1
main.main()
	/workspace/main.go:7 +0x1
pkg.worker()
	pkg/worker.go:12:3
not a frame path: nope
`
	frames := projectcheck.ParseTraceFrames(stream, "/workspace")
	want := []checks.Frame{{File: "main.go", Line: 7}, {File: "pkg/worker.go", Line: 12}}
	if len(frames) != len(want) || !slices.Equal(frames, want) {
		t.Fatalf("frames = %+v, want %+v", frames, want)
	}
}

const (
	helperEnv   = "__ENDMIN_CHECKS_HELPER"
	traceHelper = "trace"
	cargoHelper = "cargo"
	cargoJobs   = "cargo jobs: "
)

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == traceHelper {
		_, panicErr := fmt.Fprint(os.Stderr, "panic: boom\n\tmain.go:7 +0x1\n")
		_, tracebackErr := fmt.Fprint(os.Stdout, os.Getenv("GOTRACEBACK"))
		if err := errors.Join(panicErr, tracebackErr); err != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
	if os.Getenv(helperEnv) == cargoHelper {
		if _, err := fmt.Print(cargoJobs + os.Getenv("CARGO_BUILD_JOBS")); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func putCargoOnPath(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	name := cargoHelper
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), binary, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv(helperEnv, cargoHelper)
}

func TestCargoCheckRunsWithBoundedBuildJobs(t *testing.T) {
	putCargoOnPath(t)
	list := []checks.Check{{Name: "cargo-build", Kind: checks.CheckBuild, Argv: []string{cargoHelper, "build"}}}
	report := checks.Run(t.Context(), t.TempDir(), list, checks.Options{Env: append(os.Environ(), "CARGO_BUILD_JOBS=")})
	if len(report.Results) != 1 || !report.Results[0].Passed {
		t.Fatalf("report = %+v, want the cargo helper to pass", report)
	}
	want := cargoJobs + strconv.Itoa(projectcheck.ParallelJobs())
	if got := report.Results[0].Stdout; got != want {
		t.Errorf("stdout = %q, want %q since an unbounded cargo fills the temp space", got, want)
	}
}

func TestTraceCheckFrames(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(helperEnv, traceHelper)
	dir := t.TempDir()
	list := []checks.Check{{Name: "trace", Kind: checks.CheckTrace, Argv: []string{exe}}}
	report := checks.Run(context.Background(), dir, list, checks.Options{})
	if len(report.Results) != 1 {
		t.Fatalf("report = %+v", report)
	}
	result := report.Results[0]
	if result.Passed || !strings.Contains(result.Stdout, "all") {
		t.Fatalf("trace result = %+v", result)
	}
	want := checks.Frame{File: "main.go", Line: 7}
	if len(result.Frames) != 1 || result.Frames[0] != want {
		t.Fatalf("frames = %+v, want %+v", result.Frames, want)
	}
}

func TestDiags(t *testing.T) {
	text := "/workspace/internal/a/a.go:12:3: undefined: foo\n./b.go:7: something\nnot a diagnostic\n"
	diags := projectcheck.ParseDiags(text, "/workspace")
	if len(diags) != 2 {
		t.Fatalf("diags = %+v", diags)
	}
	if diags[0].File != "internal/a/a.go" || diags[0].Line != 12 || diags[0].Col != 3 || diags[0].Msg != "undefined: foo" {
		t.Fatalf("diag 0 = %+v", diags[0])
	}
	if diags[1].File != "b.go" || diags[1].Line != 7 || diags[1].Col != 0 || diags[1].Msg != "something" {
		t.Fatalf("diag 1 = %+v", diags[1])
	}
}

func TestCompare(t *testing.T) {
	baseline := checks.Report{Results: []checks.Result{
		{Name: "go-test", Kind: checks.CheckTest, Argv: []string{"go", "test"}, Tests: []checks.TestResult{
			{Pkg: "a", Name: "TestA", Action: "fail"},
			{Pkg: "a", Name: "TestB", Action: "fail"},
			{Pkg: "a", Name: "TestC", Action: "pass"},
		}},
		{Name: "go-build", Passed: false, Diags: []checks.Diag{{File: "a.go", Line: 9, Msg: "undefined: x"}}},
	}}
	current := checks.Report{Results: []checks.Result{
		{Name: "go-test", Kind: checks.CheckTest, Argv: []string{"go", "test"}, Tests: []checks.TestResult{
			{Pkg: "a", Name: "TestA", Action: "fail"},
			{Pkg: "a", Name: "TestC", Action: "fail"},
		}},
		{Name: "go-build", Passed: true},
	}}
	delta := checks.Compare(baseline, current)
	if len(delta.PreExisting) != 1 || delta.PreExisting[0].Name != "TestA" {
		t.Fatalf("pre-existing = %+v", delta.PreExisting)
	}
	if len(delta.New) != 1 || delta.New[0].Name != "TestC" {
		t.Fatalf("new = %+v", delta.New)
	}
	if len(delta.Fixed) != 2 || delta.Fixed[0].Check != "go-test" || delta.Fixed[1].Check != "go-build" {
		t.Fatalf("fixed = %+v", delta.Fixed)
	}
}

func TestCompareUnknownWhenCheckNotRun(t *testing.T) {
	baseline := checks.Report{Results: []checks.Result{
		{Name: "go-vet", Passed: true},
		{Name: "go-test", Kind: checks.CheckTest, Argv: []string{"go", "test"}, Tests: []checks.TestResult{
			{Pkg: "a", Name: "TestA", Action: "pass"},
		}},
	}}
	current := checks.Report{Results: []checks.Result{
		{Name: "go-test", Kind: checks.CheckTest, Argv: []string{"go", "test"}, Tests: []checks.TestResult{
			{Pkg: "a", Name: "TestA", Action: "pass"},
			{Pkg: "a", Name: "TestB", Action: "fail"},
		}},
		{Name: "go-build", Passed: false, Diags: []checks.Diag{{File: "a.go", Line: 3, Msg: "undefined: x"}}},
	}}
	delta := checks.Compare(baseline, current)
	if len(delta.New) != 0 {
		t.Fatalf("new = %+v", delta.New)
	}
	if len(delta.Unknown) != 2 {
		t.Fatalf("unknown = %+v", delta.Unknown)
	}
	if delta.Unknown[0].Name != "TestB" || delta.Unknown[1].Check != "go-build" {
		t.Fatalf("unknown = %+v", delta.Unknown)
	}
	if !strings.Contains(delta.Summary(), "unknown=2") || !strings.Contains(delta.Summary(), "unknown go-test/TestB") {
		t.Fatalf("summary = %q", delta.Summary())
	}
}

func TestCompareEmptyReports(t *testing.T) {
	delta := checks.Compare(checks.Report{}, checks.Report{})
	if len(delta.New) != 0 || len(delta.PreExisting) != 0 || len(delta.Fixed) != 0 {
		t.Fatalf("delta = %+v", delta)
	}
	if !slices.Equal(checks.ReportNames(checks.Report{}), []string{}) {
		t.Fatal("an empty report has no names")
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func names(list []checks.Check) []string {
	out := make([]string, 0, len(list))
	for _, check := range list {
		out = append(out, check.Name)
	}
	return out
}

func TestDetectPackageScripts(t *testing.T) {
	root := t.TempDir()
	body, err := json.Marshal(map[string]any{"scripts": map[string]string{"build": "tsc", "test": "vitest", "lint": "eslint ."}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "package.json"), string(body))
	list, err := checks.Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"npm-build", "npm-test", "npm-lint"}) {
		t.Fatalf("checks = %v", names(list))
	}
	if !slices.Equal(list[1].Argv, []string{"npm", "run", "test"}) {
		t.Fatalf("npm-test = %+v", list[1])
	}
}

func TestDetectMakeTargets(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "Makefile"), "all: build\n\nbuild:\n\tgo build ./...\n\ntest:\n\tgo test ./...\n\ndocs:\n\t@echo docs\n")
	list, err := checks.Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"make-build", "make-test"}) {
		t.Fatalf("checks = %v", names(list))
	}
}

func TestDetectTaskfileNamespacedTargetsOnce(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "Taskfile.yml"), "version: '3'\ntasks:\n  build:\n    cmds: [go build]\n  test:\n    cmds: [go test ./...]\n  test:go-git:\n    cmds: [go test ./git/...]\n")
	list, err := checks.Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"task-build", "task-test"}) {
		t.Fatalf("checks = %v", names(list))
	}
}

func TestDetectOverrideRejectsInvalid(t *testing.T) {
	for name, body := range map[string]string{
		"not an array":    `{"name":"a"}`,
		"empty argv":      `[{"name":"a","argv":[]}]`,
		"empty command":   `[{"name":"a","argv":[" "]}]`,
		"missing name":    `[{"name":"","argv":["true"]}]`,
		"unknown kind":    `[{"name":"a","argv":["true"],"kind":"deploy"}]`,
		"duplicate names": `[{"name":"a","argv":["true"]},{"name":"a","argv":["false"]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, filepath.Join(root, ".endmin", "checks.json"), body)
			if _, err := checks.Detect(root); !errors.Is(err, checks.ErrCheckOverride) {
				t.Fatalf("want invalid check override, got %v", err)
			}
		})
	}
}

func TestSelectRejectsUnknown(t *testing.T) {
	list := []checks.Check{{Name: "go-test", Kind: checks.CheckTest, Argv: []string{"go", "test", "./..."}}}
	if _, err := checks.Select(list, []string{"nope"}); err == nil {
		t.Fatal("an unknown check must fail")
	}
	got, err := checks.Select(list, []string{"go-test"})
	if err != nil || len(got) != 1 || got[0].Name != "go-test" {
		t.Fatalf("select = %v %v", got, err)
	}
}

func TestSelectTakesKindsAndShortNames(t *testing.T) {
	list := []checks.Check{
		{Name: "go-build", Kind: checks.CheckBuild},
		{Name: "go-vet", Kind: checks.CheckLint},
		{Name: "go-test", Kind: checks.CheckTest},
		{Name: "task-build", Kind: checks.CheckBuild},
	}
	got, err := checks.Select(list, []string{"build", "vet", "test"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(got), []string{"go-build", "go-vet", "go-test", "task-build"}) {
		t.Fatalf("select = %v", names(got))
	}
}

func TestDiffCoverage(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "codegraph", "testdata", "fixmod")
	graph, err := codegraph.Build(context.Background(), root, codegraph.Options{})
	if err != nil {
		t.Fatal(err)
	}
	profile := `mode: atomic
fixmod/a/a.go:19.45,21.2 1 1
fixmod/a/a.go:23.38,23.47 1 1
fixmod/a/a.go:25.21,31.2 2 0
`
	diff := `diff --git a/a/a.go b/a/a.go
--- a/a/a.go
+++ b/a/a.go
@@ -23,1 +23,1 @@
-func helper(n int) int { return n }
+func helper(n int) int { return n + 1 }
@@ -28,1 +28,1 @@
-	total += Alpha{}.Apply()
+	total += Alpha{}.Apply() + Beta{}.Apply()
`
	result := checks.DiffCoverage(profile, diff, graph)
	if !slices.Contains(result.CoveredLines, "a/a.go:23") {
		t.Fatalf("covered = %v", result.CoveredLines)
	}
	if !slices.Contains(result.UncoveredLines, "a/a.go:28") {
		t.Fatalf("uncovered = %v", result.UncoveredLines)
	}
	if len(result.UncoveredDecls) != 1 || result.UncoveredDecls[0].ID != "fixmod/a.UsePaths" {
		t.Fatalf("uncovered decls = %+v", result.UncoveredDecls)
	}
}

func TestDiffCoverageIgnoresOtherFiles(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "codegraph", "testdata", "fixmod")
	graph, err := codegraph.Build(context.Background(), root, codegraph.Options{})
	if err != nil {
		t.Fatal(err)
	}
	profile := "mode: atomic\nfmt/print.go:10.1,12.2 1 0\n"
	result := checks.DiffCoverage(profile, "+++ b/a/a.go\n@@ -20,1 +20,1 @@\n", graph)
	if len(result.UncoveredLines) != 0 || len(result.UncoveredDecls) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestImpactedNarrowsGoTests(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "codegraph", "testdata", "fixmod")
	graph, err := codegraph.Build(context.Background(), root, codegraph.Options{})
	if err != nil {
		t.Fatal(err)
	}
	run, err := graph.Definition("fixmod/a.Run")
	if err != nil {
		t.Fatal(err)
	}
	diff := fmt.Sprintf("+++ b/a/a.go\n@@ -%d,1 +%d,1 @@\n-old\n+new\n", run.Line, run.Line)
	list := []checks.Check{{Name: "go-test", Kind: checks.CheckTest, Argv: []string{"go", "test", "-json", "-count=1", "./..."}}}
	narrowed := checks.Impacted(graph, diff, list)
	if len(narrowed) != 1 {
		t.Fatalf("checks = %+v", narrowed)
	}
	argv := strings.Join(narrowed[0].Argv, " ")
	if !strings.Contains(argv, "-run ^(TestRun)$") || !strings.Contains(argv, "./a") {
		t.Fatalf("argv = %q", argv)
	}
	if unchanged := checks.Impacted(graph, "", list); !slices.Equal(unchanged[0].Argv, list[0].Argv) {
		t.Fatalf("empty diff narrowed the checks: %v", unchanged[0].Argv)
	}
}

func impactedArgv(t *testing.T, testName string) []string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module m\n\ngo 1.24\n")
	write(t, filepath.Join(root, "a", "a.go"), usedSource)
	write(t, filepath.Join(root, "a", "a_test.go"), "package a\n\nimport \"testing\"\n\nfunc "+testName+"(t *testing.T) { Used() }\n")
	graph, err := codegraph.Build(t.Context(), root, codegraph.Options{})
	if err != nil {
		t.Fatal(err)
	}
	list := []checks.Check{{Name: "go-test", Kind: checks.CheckTest, Argv: []string{"go", "test", "./..."}}}
	return checks.Impacted(graph, "+++ b/a/a.go\n@@ -3,1 +3,1 @@\n-old\n+new\n", list)[0].Argv
}

func testNameFillingPattern(patternBytes int) string {
	return "Test" + strings.Repeat("x", patternBytes-len("^(Test)$"))
}

func TestImpactedNamesATestPatternOfTheByteLimit(t *testing.T) {
	t.Parallel()
	if argv := impactedArgv(t, testNameFillingPattern(16<<10)); !slices.Contains(argv, "-run") {
		t.Errorf("argv has %d arguments and no -run, want a 16 KiB pattern kept", len(argv))
	}
}

func TestImpactedRunsWholePackagesForATestPatternOverTheByteLimit(t *testing.T) {
	t.Parallel()
	argv := impactedArgv(t, testNameFillingPattern(16<<10+1))
	if want := []string{"go", "test", "-json", "-count=1", "./a"}; !slices.Equal(argv, want) {
		t.Errorf("argv = %.200q, want %q with no name filter above the byte limit", argv, want)
	}
}

func TestDetectPytestOnlyWithTestConfiguration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pyproject.toml")
	write(t, path, "[project]\nname = 'calc'\n")
	if list, err := checks.Detect(root); err != nil || len(list) != 0 {
		t.Fatalf("plain Python project checks = %v, %v", list, err)
	}
	write(t, path, "[tool.pytest.ini_options]\n")
	list, err := checks.Detect(root)
	if err != nil || len(list) != 1 || list[0].Name != "pytest-test" || !slices.Equal(list[0].Argv, []string{"pytest"}) {
		t.Fatalf("pytest checks = %v, %v", list, err)
	}
}

func BenchmarkVerboseTest(b *testing.B) {
	stream := strings.Repeat(`{"Action":"output","Package":"pkg","Test":"TestVerbose","Output":"diagnostic output from test case\n"}`+"\n", 1000)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		projectcheck.ParseTests(stream)
	}
}

func TestIncompleteBaselineStillComparesOtherChecks(t *testing.T) {
	root := t.TempDir()
	before := checks.Run(t.Context(), root, []checks.Check{{Name: "go-build", Source: checks.CheckSourceAuto, Argv: []string{"go", "build", "./..."}}}, checks.Options{Baseline: true})
	if len(before.Results) != 1 || !strings.Contains(before.Results[0].Error, "no go.mod in HEAD") {
		t.Fatal(before)
	}
	before.Results = append(before.Results, checks.Result{Name: "lint", Passed: true})
	after := checks.Report{Results: []checks.Result{{Name: "go-build", Code: 1}, {Name: "lint", Code: 1}}}
	delta := checks.Compare(before, after)
	if len(delta.Unknown) != 1 || delta.Unknown[0].Check != "go-build" || len(delta.New) != 1 || delta.New[0].Check != "lint" {
		t.Fatal(delta)
	}
}

func TestChecksStopOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := checks.Run(ctx, t.TempDir(), []checks.Check{{Name: "build"}, {Name: "test"}}, checks.Options{})
	if len(r.Results) != 1 || r.Passed() || !r.Results[0].Incomplete() {
		t.Fatal(r)
	}
}
