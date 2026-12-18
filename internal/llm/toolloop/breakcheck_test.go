package toolloop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	return goBreakCheckTool(workspace{root: dir}).Run(t.Context(), json.RawMessage(args))
}

func assertRestored(t *testing.T, dir string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, "calc.go"))
	if err != nil || string(got) != string(want) {
		t.Fatalf("calc.go after go_break_check = %q, %v; want it restored byte for byte", got, err)
	}
}

func TestGoBreakCheckReportsABreakTheTestCatches(t *testing.T) {
	dir, original := breakModule(t)
	out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return a + b","new":"return a - b","run":"TestAdd"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "caught") || !strings.Contains(out, "Add(2, 3) != 5") {
		t.Fatalf("go_break_check on a guarded line = %q, want caught with the failing assertion", out)
	}
	assertRestored(t, dir, original)
}

func TestGoBreakCheckReportsABreakNoTestCatches(t *testing.T) {
	dir, original := breakModule(t)
	out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return n * 2","new":"return n * 3","run":"TestAdd"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "NOT caught") {
		t.Fatalf("go_break_check on an unguarded line = %q, want NOT caught", out)
	}
	assertRestored(t, dir, original)
}

func TestGoBreakCheckReportsARunPatternThatMatchedNothing(t *testing.T) {
	dir, original := breakModule(t)
	out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return a + b","new":"return a - b","run":"TestTypo"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "not checked") {
		t.Fatalf("go_break_check with a run pattern matching no test = %q, want not checked", out)
	}
	assertRestored(t, dir, original)
}

func TestGoBreakCheckCallsABreakThatDoesNotCompileInconclusive(t *testing.T) {
	dir, original := breakModule(t)
	out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return a + b","new":"return a +","run":"TestAdd"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "inconclusive") {
		t.Fatalf("go_break_check with a break that does not compile = %q, want inconclusive, not caught", out)
	}
	assertRestored(t, dir, original)
}

func TestGoBreakCheckRefusesAnAmbiguousOldString(t *testing.T) {
	dir, original := breakModule(t)
	if out, err := runBreakCheck(t, dir, `{"path":"calc.go","old":"return","new":"panic(0); return","run":"TestAdd"}`); err == nil {
		t.Fatalf("go_break_check with old occurring twice = %q, want an error before any change", out)
	}
	assertRestored(t, dir, original)
}
