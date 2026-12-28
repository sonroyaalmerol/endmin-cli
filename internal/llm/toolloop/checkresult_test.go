package toolloop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const checkedTests = `package m

import "testing"

func TestOK(t *testing.T) { t.Log("quiet log") }

func TestSkipped(t *testing.T) { t.Skip("later") }

func TestBad(t *testing.T) { t.Error("boom") }
`

func runProjectTests(t *testing.T, filter string) (string, *projectcheck.Result, string) {
	t.Helper()
	root := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module example.com/m\n\ngo 1.24\n", "m_test.go": checkedTests} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	var result *projectcheck.Result
	var report string
	loop := &Loop{Client: &llm.Client{}, Gate: AllowAll, OnEvent: func(event LoopEvent) {
		result, report = event.Check, event.Text
	}}
	call := llm.ToolCall{ID: "c", Name: ProjectCheckToolName, Arguments: `{"kind":"test","run":"` + filter + `"}`}
	loop.runCall(t.Context(), map[string]Tool{ProjectCheckToolName: projectCheckTool(ws)}, spec.Schema{}, call, nil)
	if result == nil {
		t.Fatalf("the result event of %q carries no structured result, want one", report)
	}
	return report, result, ws.root
}

func TestAPassingProjectTestReportsItsCountsAndWorkspace(t *testing.T) {
	report, result, root := runProjectTests(t, "TestOK|TestSkipped")
	if result.Status != projectcheck.StatusPassed || !result.Complete || result.Passed != 1 || result.Skipped != 1 || result.Root != root {
		t.Errorf("result = %+v, want a complete pass of one test and one skip in %s", result, root)
	}
	if !strings.HasSuffix(report, ": pass") || strings.Contains(report, "-json") {
		t.Errorf("report = %q, want the plain pass line of the requested command", report)
	}
}

func TestAFailingProjectTestNamesTheFailureWithoutPassingOutput(t *testing.T) {
	report, result, _ := runProjectTests(t, "TestOK|TestBad")
	if result.Status != projectcheck.StatusFailed || !slices.Equal(result.FailedTests, []projectcheck.TestID{{Package: "example.com/m", Name: "TestBad"}}) || len(result.Diagnostics) == 0 {
		t.Errorf("result = %+v, want a failure naming TestBad with its diagnostic", result)
	}
	if !strings.Contains(report, "boom") || strings.Contains(report, "quiet log") || strings.Contains(report, `"Action"`) {
		t.Errorf("report = %q, want the failing output as text and nothing of the passing test", report)
	}
}

func TestAProjectTestOfOnlySkippedTestsIsEmpty(t *testing.T) {
	report, result, _ := runProjectTests(t, "TestSkipped")
	if result.Status != projectcheck.StatusEmpty || !strings.Contains(report, "no tests ran") {
		t.Errorf("result = %+v, report = %q, want an empty selection since no test ran", result, report)
	}
}

func TestPytestThatCollectsNothingIsEmpty(t *testing.T) {
	result := checkResult("/work", "test", []string{"pytest"}, &process.RunResult{Code: 5})
	if result.Status != projectcheck.StatusEmpty {
		t.Errorf("status = %s, want empty since pytest exit 5 means it collected no test", result.Status)
	}
}

func TestACheckWithDroppedOutputIsIncomplete(t *testing.T) {
	result := checkResult("/work", "build", []string{"go", "build"}, &process.RunResult{Dropped: true})
	if result.Complete {
		t.Error("a run with dropped output is complete, want incomplete")
	}
}

func runScopedTests(t *testing.T, selection projectcheck.Selection) (string, projectcheck.Result) {
	t.Helper()
	root := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module example.com/m\n\ngo 1.24\n", "m_test.go": checkedTests} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	ws.checkSelector = func(context.Context, projectcheck.Request) (projectcheck.Selection, error) { return selection, nil }
	var result projectcheck.Result
	var report string
	loop := &Loop{Client: &llm.Client{}, Gate: AllowAll, OnEvent: func(event LoopEvent) {
		if event.Check != nil {
			result, report = *event.Check, event.Text
		}
	}}
	call := llm.ToolCall{ID: "c", Name: ProjectCheckToolName, Arguments: `{"kind":"test","scope":"impacted"}`}
	loop.runCall(t.Context(), map[string]Tool{ProjectCheckToolName: projectCheckTool(ws)}, spec.Schema{}, call, nil)
	return report, result
}

func TestAScopedProjectTestRunsOnlyTheSelectionAndAsksForTheFullCheck(t *testing.T) {
	report, result := runScopedTests(t, projectcheck.Selection{Run: "^TestOK$"})
	if result.Passed != 1 || result.Failed != 0 || !result.Focused || result.Scope != projectcheck.ScopeImpacted {
		t.Errorf("result = %+v, want a focused pass of TestOK alone", result)
	}
	if !strings.Contains(report, "without scope before you submit") {
		t.Errorf("report = %q, want it to ask for the full check", report)
	}
}

func TestAScopedProjectTestThatFellBackSaysWhy(t *testing.T) {
	report, result := runScopedTests(t, projectcheck.Selection{Fallback: "no test reaches the change"})
	if result.Focused || result.Failed != 1 || result.Fallback != "no test reaches the change" {
		t.Errorf("result = %+v, want the full suite with the fallback recorded", result)
	}
	if !strings.HasPrefix(report, "scope impacted fell back: no test reaches the change\n") {
		t.Errorf("report = %q, want the fallback named first", report)
	}
}

func checkWithNested(t *testing.T, kind string, files map[string]string) (string, projectcheck.Result) {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	ws.touchedProjects = func(context.Context) []projectcheck.Command {
		return projectcheck.Touched(root, []string{"svc/svc.go"})
	}
	var slot checkSlot
	report, err := projectCheckTool(ws).Run(context.WithValue(t.Context(), checkSlotKey{}, &slot), json.RawMessage(`{"kind":"`+kind+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	return report, *slot.result
}

const (
	passingTest = "import \"testing\"\n\nfunc TestOne(t *testing.T) {}\n"
	failingTest = "import \"testing\"\n\nfunc TestTwo(t *testing.T) { t.Fatal(\"broken\") }\n"
)

func TestAFullCheckRunsTheNestedProjectsTheChangeTouches(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.24\n", "m_test.go": "package m\n\n" + passingTest,
		"svc/go.mod": "module example.com/svc\n\ngo 1.24\n", "svc/svc_test.go": "package svc\n\n" + failingTest,
	}
	report, result := checkWithNested(t, "test", files)
	want := []projectcheck.TestID{{Dir: "svc", Package: "example.com/svc", Name: "TestTwo"}}
	if result.PassedCheck() || result.Passed != 1 || !slices.Equal(result.FailedTests, want) {
		t.Errorf("result = %+v, want the nested failure to fail the check", result)
	}
	if !strings.Contains(report, "svc: ") || strings.Contains(report, "focused check") {
		t.Errorf("report = %q, want both projects and no focus note", report)
	}
	files["svc/svc_test.go"] = "package svc\n\n" + passingTest
	if report, result := checkWithNested(t, "test", files); !result.PassedCheck() || result.Passed != 2 {
		t.Errorf("result = %+v from %q, want both suites to verify the workspace", result, report)
	}
}

func TestEveryTestTargetOfANestedProjectCounts(t *testing.T) {
	report, result := checkWithNested(t, "test", map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.24\n", "m_test.go": "package m\n\n" + passingTest,
		"svc/go.mod": "module example.com/svc\n\ngo 1.24\n", "svc/svc_test.go": "package svc\n\n" + passingTest,
		"svc/Makefile": "test:\n\t@exit 1\n",
	})
	if result.PassedCheck() || result.Passed != 2 || !strings.Contains(report, "svc: ") {
		t.Errorf("result = %+v from %q, want the failing make target to fail the check", result, report)
	}
}
