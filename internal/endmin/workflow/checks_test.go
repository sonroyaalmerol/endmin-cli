package workflow_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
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
