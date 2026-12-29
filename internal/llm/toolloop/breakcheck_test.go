package toolloop

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

const breakSource = "package calc\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n\nfunc Double(n int) int {\n\treturn n * 2\n}\n"

// breakModule writes a module whose test covers Add but not Double, and
// returns its root and the bytes of calc.go.
func breakModule(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":       "module calc\n\ngo 1.22\n",
		"calc.go":      breakSource,
		"calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal(\"Add(2, 3) != 5\")\n\t}\n}\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, []byte(breakSource)
}

func runBreakCheck(t *testing.T, dir, args string) (string, error) {
	t.Helper()
	return breakCheckTool(workspace{root: dir}).Run(t.Context(), json.RawMessage(args))
}

func assertRestored(t *testing.T, dir string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, "calc.go"))
	if err != nil || string(got) != string(want) {
		t.Fatalf("calc.go after break_check = %q, %v; want it restored byte for byte", got, err)
	}
}

func TestBreakCheckReportsABreakTheTestCatches(t *testing.T) {
	dir, original := breakModule(t)
	got, out := recordBreakCheck(t, dir, breakAdd)
	if got.Baseline != MutationPassed || got.Mutated != MutationFailed || got.Restoration != RestorationDone || got.Final != MutationPassed {
		t.Fatalf("mutation = %+v, want a passing baseline, a failing break, a restored file and a passing rerun", got)
	}
	if !strings.HasPrefix(out, "caught") || !strings.Contains(out, "Add(2, 3) != 5") {
		t.Fatalf("break_check on a guarded line = %q, want caught with the failing assertion", out)
	}
	assertRestored(t, dir, original)
}

func TestBreakCheckReportsABreakNoTestCatches(t *testing.T) {
	dir, original := breakModule(t)
	out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return n * 2","new":"return n * 3","run":"TestAdd"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "NOT caught") {
		t.Fatalf("break_check on an unguarded line = %q, want NOT caught", out)
	}
	assertRestored(t, dir, original)
}

func TestBreakCheckReportsARunPatternThatMatchedNothing(t *testing.T) {
	dir, original := breakModule(t)
	out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return a + b","new":"return a - b","run":"TestTypo"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "not checked") {
		t.Fatalf("break_check with a run pattern matching no test = %q, want not checked", out)
	}
	assertRestored(t, dir, original)
}

func TestBreakCheckCallsABreakThatDoesNotCompileInconclusive(t *testing.T) {
	dir, original := breakModule(t)
	out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return a + b","new":"return a +","run":"TestAdd"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "inconclusive") {
		t.Fatalf("break_check with a break that does not compile = %q, want inconclusive, not caught", out)
	}
	assertRestored(t, dir, original)
}

func TestBreakCheckRefusesAnAmbiguousOldString(t *testing.T) {
	dir, original := breakModule(t)
	if out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return","new":"panic(0); return","run":"TestAdd"}`); err == nil {
		t.Fatalf("break_check with old occurring twice = %q, want an error before any change", out)
	}
	assertRestored(t, dir, original)
}

func TestBreakCheckWithNativeRunners(t *testing.T) {
	for _, tc := range []struct{ runner, path, source, testPath, test, filter string }{
		{"pytest", "calc.py", "def add(a,b): return a + b\n", "test_calc.py", "from calc import add\ndef test_add(): assert add(2,3)==5\n", "test_add"},
		{"node", "calc.cjs", "module.exports = (a,b) => a + b;", "calc.test.cjs", "require('node:test')('sum',()=>require('node:assert').strictEqual(require('./calc.cjs')(2,3),5))", "sum"},
		{"cargo", "src/lib.rs", "fn add(a:i32,b:i32)->i32 {a + b}\n#[test] fn sum(){assert_eq!(add(2,3),5);}", "Cargo.toml", "[package]\nname='calc'\nversion='0.1.0'\nedition='2021'\n", "sum"},
	} {
		t.Run(tc.runner, func(t *testing.T) {
			if _, err := exec.LookPath(tc.runner); err != nil {
				t.Skip("native runner not installed")
			}
			if tc.runner == "pytest" {
				t.Setenv("PYTEST_DISABLE_PLUGIN_AUTOLOAD", "1")
			}
			dir := t.TempDir()
			for path, body := range map[string]string{tc.path: tc.source, tc.testPath: tc.test} {
				full := filepath.Join(dir, path)
				if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := json.Marshal(map[string]string{"path": tc.path, "runner": tc.runner, "old": "a + b", "new": "a - b", "run": tc.filter})
			if err != nil {
				t.Fatal(err)
			}
			out, err := runBreakCheck(t, dir, string(raw))
			if err != nil || !strings.HasPrefix(out, "caught:") {
				t.Fatalf("expected caught, got %q (%v)", out, err)
			}
			if got, err := os.ReadFile(filepath.Join(dir, tc.path)); err != nil || string(got) != tc.source {
				t.Fatalf("file was not restored: %q, %v", got, err)
			}
		})
	}
}

func TestBreakCheckDoesNotCreditPreexistingFailures(t *testing.T) {
	dir, source := breakModule(t)
	bad := strings.Replace(string(source), "a + b", "a - b", 1)
	if err := os.WriteFile(filepath.Join(dir, "calc.go"), []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	got, out := recordBreakCheck(t, dir, `{"path":"calc.go","old":"n * 2","new":"n * 3","run":"TestAdd"}`)
	if got.Baseline != MutationFailed || got.Mutated != MutationNotRun || got.Restoration != RestorationNotNeeded || got.Final != MutationNotRun {
		t.Fatalf("mutation = %+v, want only the failed baseline since no break was applied", got)
	}
	if !strings.HasPrefix(out, "inconclusive: baseline") {
		t.Fatalf("already failing test credited as a catch: %q", out)
	}
	assertRestored(t, dir, []byte(bad))
}

func recordBreakCheck(t *testing.T, dir, args string) (MutationResult, string) {
	t.Helper()
	var recorded []MutationResult
	tool := breakCheckTool(workspace{root: dir, onMutation: func(m MutationResult) { recorded = append(recorded, m) }})
	out, err := tool.Run(t.Context(), json.RawMessage(args))
	if len(recorded) != 1 {
		t.Fatalf("recorded %d mutations (%q, %v), want one for one break_check", len(recorded), out, err)
	}
	if (err != nil) != (recorded[0].Restoration == RestorationFailed) {
		t.Fatalf("restoration = %v, error = %v", recorded[0].Restoration, err)
	}
	return recorded[0], out
}

func replaceBreakTest(t *testing.T, dir, onFailure string) {
	t.Helper()
	source := "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestAdd(t *testing.T) {\n\tif _, err := os.Stat(\"tripped\"); err == nil {\n\t\tt.Fatal(\"tripped\")\n\t}\n\tif Add(2, 3) != 5 {\n\t\t" + onFailure + "\n\t\tt.Fatal(\"wrong sum\")\n\t}\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "calc_test.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
}

const breakAdd = `{"path":"calc.go","old":"return a + b","new":"return a - b","run":"TestAdd"}`

func TestBreakCheckReportsAFinalRerunThatFails(t *testing.T) {
	dir, _ := breakModule(t)
	replaceBreakTest(t, dir, `if err := os.WriteFile("tripped", nil, 0o600); err != nil { t.Log(err) }`)
	got, out := recordBreakCheck(t, dir, breakAdd)
	if got.Final != MutationFailed || !strings.Contains(out, "rerun on the restored file did not pass") {
		t.Fatalf("mutation = %+v, output %q, want the failing rerun recorded and reported", got, out)
	}
}

func TestBreakCheckRecordsAFailedRestoration(t *testing.T) {
	dir, _ := breakModule(t)
	replaceBreakTest(t, dir, `if err := os.Remove("calc.go"); err != nil { t.Log(err) }; if err := os.Mkdir("calc.go", 0o700); err != nil { t.Log(err) }`)
	got, _ := recordBreakCheck(t, dir, breakAdd)
	if got.Restoration != RestorationFailed || got.Final != MutationNotRun {
		t.Fatalf("mutation = %+v, want a failed restoration and no rerun on a dirty file", got)
	}
}

func TestProjectCheckRunsDeclaredBuildScripts(t *testing.T) {
	for _, tc := range []struct{ runner, file, body string }{
		{"npm", "package.json", `{"scripts":{"test":"node --version"}}`},
		{"make", "Makefile", "test:\n\t@echo ok\n"},
		{"task", "Taskfile.yml", "version: '3'\ntasks:\n  test:\n    cmds: ['echo ok']\n"},
	} {
		t.Run(tc.runner, func(t *testing.T) {
			if _, err := exec.LookPath(tc.runner); err != nil {
				t.Skip("native runner not installed")
			}
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, tc.file), []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			tool := projectCheckTool(workspace{root: root})
			list, err := tool.Run(t.Context(), json.RawMessage(`{"kind":"list"}`))
			if err != nil || !strings.Contains(list, tc.runner+"-test") {
				t.Fatalf("missing native target: %q, %v", list, err)
			}
			out, err := tool.Run(t.Context(), json.RawMessage(`{"kind":"test"}`))
			if err != nil || !strings.HasPrefix(out, tc.runner+" ") || !strings.HasSuffix(out, ": pass") {
				t.Fatalf("check failed: %q, %v", out, err)
			}
		})
	}
}

func TestNestedVerificationNeedsTheWholeWorkspace(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	root := t.TempDir()
	for _, dir := range []string{"client", "server"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "one.test.cjs"), []byte("require('node:test')('sum',()=>{})"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tool := projectCheckTool(workspace{root: root})
	var slot checkSlot
	ctx := context.WithValue(t.Context(), checkSlotKey{}, &slot)
	if _, err := tool.Run(ctx, json.RawMessage(`{"kind":"test","dir":"../outside"}`)); err == nil {
		t.Fatal("directory escape accepted")
	}
	if _, err := tool.Run(ctx, json.RawMessage(`{"kind":"test","dir":"client"}`)); err != nil || slot.Result == nil || slot.Result.PassedCheck() {
		t.Fatalf("partial result %+v %v", slot.Result, err)
	}
	if _, err := tool.Run(ctx, json.RawMessage(`{"kind":"test"}`)); err != nil || !slot.Result.PassedCheck() || slot.Result.Passed != 2 {
		t.Fatalf("full result %+v %v", slot.Result, err)
	}
	for dir, body := range map[string]string{"client": "require('node:test')('sum',()=>{throw 1})", "server": "require('node:test').skip('sum')"} {
		if err := os.WriteFile(filepath.Join(root, dir, "one.test.cjs"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tool.Run(ctx, json.RawMessage(`{"kind":"test"}`)); err != nil || slot.Result.Status != projectcheck.StatusFailed || slot.Result.Failed != 1 {
		t.Fatalf("failure hidden by a later empty suite: %+v %v", slot.Result, err)
	}
}

func TestBreakCheckRunsTheTestsOfTheFocusedRunner(t *testing.T) {
	dir, original := breakModule(t)
	if err := os.WriteFile(filepath.Join(dir, "Taskfile.yml"), []byte("tasks:\n  test:\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tools := map[string]Tool{}
	for _, tool := range builtinTools(workspace{root: dir}) {
		tools[tool.Name] = tool
	}
	if out, err := tools[ProjectCheckToolName].Run(t.Context(), json.RawMessage(`{"kind":"test","run":"TestAdd","runner":"go"}`)); err != nil || !strings.Contains(out, ": pass") {
		t.Fatal(out, err)
	}
	out, err := tools[BreakCheckToolName].Run(t.Context(), json.RawMessage(`{"path":"calc.go","old":"a + b","new":"a - b","run":"TestAdd"}`))
	if err != nil || !strings.HasPrefix(out, "caught") {
		t.Fatal(out, err)
	}
	assertRestored(t, dir, original)
}

func TestBreakCheckTakesTheRunnerOfTheFilesLanguage(t *testing.T) {
	dir, original := breakModule(t)
	testkit.Must(t, os.WriteFile(filepath.Join(dir, "Taskfile.yml"), []byte("tasks:\n  test:\n"), 0600))
	testkit.Must(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("one\n"), 0600))
	for _, tool := range builtinTools(workspace{root: dir}) {
		if tool.Name != BreakCheckToolName {
			continue
		}
		out, err := tool.Run(t.Context(), json.RawMessage(`{"path":"calc.go","old":"a + b","new":"a - b","run":"TestAdd"}`))
		if err != nil || !strings.HasPrefix(out, "caught") {
			t.Errorf("a Go file beside a Taskfile = %q, %v; want go test to catch it", out, err)
		}
		if _, err := tool.Run(t.Context(), json.RawMessage(`{"path":"notes.txt","old":"one","new":"two"}`)); err == nil || !strings.Contains(err.Error(), "multiple") {
			t.Errorf("a file of no language = %v, want a choice of runner", err)
		}
	}
	assertRestored(t, dir, original)
}
