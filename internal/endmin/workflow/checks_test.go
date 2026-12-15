package workflow_test

import (
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func readStream(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "go-test-fail.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGoTestJSON(t *testing.T) {
	results := workflow.ParseTests(readStream(t))
	want := []workflow.TestResult{
		{Pkg: "fix/a", Name: "TestPass", Action: "pass"},
		{Pkg: "fix/a", Name: "TestFail", Action: "fail", Elapsed: 0.01},
		{Pkg: "fix/a", Name: "TestSkip", Action: "skip"},
	}
	if len(results) != len(want) {
		t.Fatalf("results = %+v", results)
	}
	for i, result := range results {
		if result.Pkg != want[i].Pkg || result.Name != want[i].Name || result.Action != want[i].Action || result.Elapsed != want[i].Elapsed {
			t.Fatalf("result %d = %+v, want %+v", i, result, want[i])
		}
	}
	if results[1].Output == "" {
		t.Fatal("a failing test must keep its output")
	}
}

func TestGoTestJSONFrames(t *testing.T) {
	frames := workflow.ParseFrames(readStream(t), "/workspace")
	want := []workflow.Frame{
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
	frames := workflow.ParseTraceFrames(stream, "/workspace")
	want := []workflow.Frame{{File: "main.go", Line: 7}, {File: "pkg/worker.go", Line: 12}}
	if len(frames) != len(want) || !slices.Equal(frames, want) {
		t.Fatalf("frames = %+v, want %+v", frames, want)
	}
}

func TestTraceCheckFrames(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not on PATH")
	}
	dir := t.TempDir()
	list := []workflow.Check{{Name: "trace", Kind: workflow.CheckTrace, Argv: []string{"sh", "-c", `printf 'panic: boom\n\tmain.go:7 +0x1\n' >&2; printf '%s' "$GOTRACEBACK"; exit 1`}}}
	report := workflow.RunChecks(context.Background(), dir, list, workflow.CheckOpts{})
	if len(report.Results) != 1 {
		t.Fatalf("report = %+v", report)
	}
	result := report.Results[0]
	if result.Passed || !strings.Contains(result.Stdout, "all") {
		t.Fatalf("trace result = %+v", result)
	}
	want := workflow.Frame{File: "main.go", Line: 7}
	if len(result.Frames) != 1 || result.Frames[0] != want {
		t.Fatalf("frames = %+v, want %+v", result.Frames, want)
	}
}

func TestDiags(t *testing.T) {
	text := "/workspace/internal/a/a.go:12:3: undefined: foo\n./b.go:7: something\nnot a diagnostic\n"
	diags := workflow.ParseDiags(text, "/workspace")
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
	baseline := workflow.CheckReport{Results: []workflow.CheckResult{
		{Name: "go-test", Kind: workflow.CheckTest, Argv: []string{"go", "test"}, Tests: []workflow.TestResult{
			{Pkg: "a", Name: "TestA", Action: "fail"},
			{Pkg: "a", Name: "TestB", Action: "fail"},
			{Pkg: "a", Name: "TestC", Action: "pass"},
		}},
		{Name: "go-build", Passed: false, Diags: []workflow.Diag{{File: "a.go", Line: 9, Msg: "undefined: x"}}},
	}}
	current := workflow.CheckReport{Results: []workflow.CheckResult{
		{Name: "go-test", Kind: workflow.CheckTest, Argv: []string{"go", "test"}, Tests: []workflow.TestResult{
			{Pkg: "a", Name: "TestA", Action: "fail"},
			{Pkg: "a", Name: "TestC", Action: "fail"},
		}},
		{Name: "go-build", Passed: true},
	}}
	delta := workflow.CompareChecks(baseline, current)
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
	baseline := workflow.CheckReport{Results: []workflow.CheckResult{
		{Name: "go-vet", Passed: true},
		{Name: "go-test", Kind: workflow.CheckTest, Argv: []string{"go", "test"}, Tests: []workflow.TestResult{
			{Pkg: "a", Name: "TestA", Action: "pass"},
		}},
	}}
	current := workflow.CheckReport{Results: []workflow.CheckResult{
		{Name: "go-test", Kind: workflow.CheckTest, Argv: []string{"go", "test"}, Tests: []workflow.TestResult{
			{Pkg: "a", Name: "TestA", Action: "pass"},
			{Pkg: "a", Name: "TestB", Action: "fail"},
		}},
		{Name: "go-build", Passed: false, Diags: []workflow.Diag{{File: "a.go", Line: 3, Msg: "undefined: x"}}},
	}}
	delta := workflow.CompareChecks(baseline, current)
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
	delta := workflow.CompareChecks(workflow.CheckReport{}, workflow.CheckReport{})
	if len(delta.New) != 0 || len(delta.PreExisting) != 0 || len(delta.Fixed) != 0 {
		t.Fatalf("delta = %+v", delta)
	}
	if !slices.Equal(workflow.ReportNames(workflow.CheckReport{}), []string{}) {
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

func names(list []workflow.Check) []string {
	out := make([]string, 0, len(list))
	for _, check := range list {
		out = append(out, check.Name)
	}
	return out
}

func TestDetectGoModule(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module fix\n\ngo 1.27\n")
	list, err := workflow.DetectChecks(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"go-build", "go-vet", "go-test"}) {
		t.Fatalf("checks = %v", names(list))
	}
	if list[2].Kind != workflow.CheckTest || !slices.Equal(list[2].Argv, []string{"go", "test", "-json", "-count=1", "./..."}) {
		t.Fatalf("go-test = %+v", list[2])
	}
	if list[0].Source != workflow.CheckSourceAuto {
		t.Fatalf("source = %q", list[0].Source)
	}
}

func TestDetectPackageScripts(t *testing.T) {
	root := t.TempDir()
	body, err := json.Marshal(map[string]any{"scripts": map[string]string{"build": "tsc", "test": "vitest", "lint": "eslint ."}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "package.json"), string(body))
	list, err := workflow.DetectChecks(root)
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
	list, err := workflow.DetectChecks(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"make-build", "make-test"}) {
		t.Fatalf("checks = %v", names(list))
	}
}

func TestDetectOverride(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module fix\n")
	write(t, filepath.Join(root, ".endmin", "checks.json"), `[{"name":"unit","argv":["go","test","./pkg"],"kind":"test","timeoutMs":1000}]`)
	list, err := workflow.DetectChecks(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"unit"}) {
		t.Fatalf("checks = %v", names(list))
	}
	if list[0].Source != workflow.CheckSourceProject || list[0].TimeoutMS != 1000 || !workflow.HasProject(list) {
		t.Fatalf("override = %+v", list[0])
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
			if _, err := workflow.DetectChecks(root); err == nil {
				t.Fatal("an invalid override must fail")
			}
		})
	}
}

func TestDetectRepoRoot(t *testing.T) {
	list, err := workflow.DetectChecks(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	got := names(list)
	for _, want := range []string{"go-build", "go-vet", "go-test"} {
		if !slices.Contains(got, want) {
			t.Fatalf("checks = %v, want %s", got, want)
		}
	}
}

func TestSelectRejectsUnknown(t *testing.T) {
	list := []workflow.Check{{Name: "go-test", Kind: workflow.CheckTest, Argv: []string{"go", "test", "./..."}}}
	if _, err := workflow.SelectChecks(list, []string{"nope"}); err == nil {
		t.Fatal("an unknown check must fail")
	}
	got, err := workflow.SelectChecks(list, []string{"go-test"})
	if err != nil || len(got) != 1 || got[0].Name != "go-test" {
		t.Fatalf("select = %v %v", got, err)
	}
}

func TestGitAvailable(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
}

func TestDiffCoverage(t *testing.T) {
	t.Parallel()
	root := filepath.Join("testdata", "fixmod")
	graph, err := workflow.BuildCodeGraph(context.Background(), root, workflow.CodeGraphOptions{})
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
	result := workflow.DiffCoverage(profile, diff, graph)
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
	root := filepath.Join("testdata", "fixmod")
	graph, err := workflow.BuildCodeGraph(context.Background(), root, workflow.CodeGraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	profile := "mode: atomic\nfmt/print.go:10.1,12.2 1 0\n"
	result := workflow.DiffCoverage(profile, "+++ b/a/a.go\n@@ -20,1 +20,1 @@\n", graph)
	if len(result.UncoveredLines) != 0 || len(result.UncoveredDecls) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestConsumeCoverageRemovesProfile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(path, []byte("mode: atomic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := workflow.CheckReport{Results: []workflow.CheckResult{{Name: "go-test", Coverage: path}}}
	profile := workflow.ConsumeCoverage(&report)
	if !strings.Contains(profile, "mode: atomic") {
		t.Fatalf("profile = %q", profile)
	}
	if report.Results[0].Coverage != "" {
		t.Fatalf("coverage path = %q", report.Results[0].Coverage)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the temp profile must be removed: %v", err)
	}
}
