package checks_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/checks"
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
	results := checks.ParseTests(readStream(t))
	want := []checks.TestResult{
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
	frames := checks.ParseFrames(readStream(t), "/workspace")
	want := checks.Frame{File: "internal/a/a.go", Line: 40, Test: "TestFail"}
	if len(frames) != 1 || frames[0] != want {
		t.Fatalf("frames = %+v, want %+v", frames, want)
	}
}

func TestDiags(t *testing.T) {
	text := "/workspace/internal/a/a.go:12:3: undefined: foo\n./b.go:7: something\nnot a diagnostic\n"
	diags := checks.ParseDiags(text, "/workspace")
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
		{Name: "go-test", Kind: checks.KindTest, Argv: []string{"go", "test"}, Tests: []checks.TestResult{
			{Pkg: "a", Name: "TestA", Action: "fail"},
			{Pkg: "a", Name: "TestB", Action: "fail"},
			{Pkg: "a", Name: "TestC", Action: "pass"},
		}},
		{Name: "go-build", Passed: false, Diags: []checks.Diag{{File: "a.go", Line: 9, Msg: "undefined: x"}}},
	}}
	current := checks.Report{Results: []checks.Result{
		{Name: "go-test", Kind: checks.KindTest, Argv: []string{"go", "test"}, Tests: []checks.TestResult{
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
		{Name: "go-test", Kind: checks.KindTest, Argv: []string{"go", "test"}, Tests: []checks.TestResult{
			{Pkg: "a", Name: "TestA", Action: "pass"},
		}},
	}}
	current := checks.Report{Results: []checks.Result{
		{Name: "go-test", Kind: checks.KindTest, Argv: []string{"go", "test"}, Tests: []checks.TestResult{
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
