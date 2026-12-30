package coding_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const bodySource = "package retry\n\nfunc Retry(n int) int { return backoff(n) }\n\nfunc backoff(n int) int {\n\treturn n * 2\n}\n"

// TestCodeDefinitionBodyReturnsOnlyThatDeclaration pins that code_definition
// with body returns the declaration's source and nothing else of the file, so
// the orchestrator can read one function without reading the file.
func TestCodeDefinitionBodyReturnsOnlyThatDeclaration(t *testing.T) {
	e := newEnv(t)
	must.OK(t, os.WriteFile(filepath.Join(e.project, "go.mod"), []byte("module retrymod\n\ngo 1.22\n"), 0o600))
	must.OK(t, os.WriteFile(filepath.Join(e.project, "retry.go"), []byte(bodySource), 0o600))
	e.fake.SetAllTools(append(e.fake.All(), coding.ToolCodeDefinition))
	e.startResearch("Map the retry pipeline.")

	res, err := e.execute(coding.ToolCodeDefinition, `{"symbol":"retrymod.backoff","body":true}`)
	must.OK(t, err)
	if !strings.Contains(res.Text, "6\t\treturn n * 2") {
		t.Fatalf("code_definition body = %q, want backoff's numbered source", res.Text)
	}
	if strings.Contains(res.Text, "func Retry(") {
		t.Fatalf("code_definition body = %q, want only backoff, not the rest of the file", res.Text)
	}
	res, err = e.execute(coding.ToolCodeDefinition, `{"symbol":"retrymod.backoff"}`)
	must.OK(t, err)
	if strings.Contains(res.Text, "return n * 2") {
		t.Fatalf("code_definition without body = %q, want the location only", res.Text)
	}
}
