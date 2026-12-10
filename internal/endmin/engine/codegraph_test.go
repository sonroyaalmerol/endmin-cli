package engine_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
)

func TestCodeToolsDuringResearch(t *testing.T) {
	e := newEnv(t)
	must(t, os.WriteFile(filepath.Join(e.project, "go.mod"), []byte("module retrymod\n\ngo 1.22\n"), 0o600))
	source := "package retry\n\nfunc Retry(n int) int { return backoff(n) }\n\nfunc backoff(n int) int { return n }\n"
	must(t, os.WriteFile(filepath.Join(e.project, "retry.go"), []byte(source), 0o600))
	e.fake.SetAllTools(append(e.fake.All(), engine.ToolGetSymbols, engine.ToolCodeSymbols, engine.ToolCodeDefinition, engine.ToolCodeCallers, engine.ToolCodeCallees, engine.ToolCodeImpact))
	e.startResearch("Map the retry pipeline.")

	for _, name := range []string{engine.ToolGetSymbols, engine.ToolCodeSymbols, engine.ToolCodeDefinition, engine.ToolCodeCallers, engine.ToolCodeCallees, engine.ToolCodeImpact} {
		if !slices.Contains(e.activeTools(), name) {
			t.Fatalf("active tools %v lack %q", e.activeTools(), name)
		}
	}

	res, err := e.execute("get_symbols", `{"path":"retry.go"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go") || !strings.Contains(res.Text, "func Retry") || !strings.Contains(res.Text, "symbols shown") {
		t.Fatalf("get_symbols = %q", res.Text)
	}

	res, err = e.execute("code_symbols", `{"query":"Retry"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go:") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_symbols = %q", res.Text)
	}

	res, err = e.execute("code_definition", `{"symbol":"retrymod.backoff"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go:5") {
		t.Fatalf("code_definition = %q", res.Text)
	}

	res, err = e.execute("code_callers", `{"symbol":"backoff"}`)
	must(t, err)
	if !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_callers = %q", res.Text)
	}

	res, err = e.execute("code_callees", `{"symbol":"Retry","depth":2}`)
	must(t, err)
	if !strings.Contains(res.Text, ".backoff") {
		t.Fatalf("code_callees = %q", res.Text)
	}

	res, err = e.execute("code_impact", `{"symbols":["retrymod.backoff"]}`)
	must(t, err)
	if !strings.Contains(res.Text, "affected decls=") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_impact = %q", res.Text)
	}

	res, err = e.execute("code_impact", `{"diff":true}`)
	must(t, err)
	if !strings.Contains(res.Text, "affected decls=") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_impact diff = %q", res.Text)
	}

	if _, err := e.execute("code_symbols", `{}`); err == nil {
		t.Fatal("code_symbols accepted an empty query")
	}
	if _, err := e.execute("code_impact", `{}`); err == nil {
		t.Fatal("code_impact accepted no target")
	}
}
