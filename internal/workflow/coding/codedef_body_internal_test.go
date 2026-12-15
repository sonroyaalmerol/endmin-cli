package coding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkerCodeDefinitionBodyReturnsTheSource pins the worker copy of
// code_definition: with body it returns the declaration's source lines.
func TestWorkerCodeDefinitionBodyReturnsTheSource(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module retrymod\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := "package retry\n\nfunc Retry(n int) int { return backoff(n) }\n\nfunc backoff(n int) int {\n\treturn n * 2\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "retry.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, tool := range implementerCodeTools(dir, nil) {
		if tool.Name != CodeDefinitionTool {
			continue
		}
		found = true
		out, err := tool.Run(t.Context(), json.RawMessage(`{"symbol":"retrymod.backoff","body":true}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "     6\t\treturn n * 2") || strings.Contains(out, "func Retry(") {
			t.Fatalf("worker code_definition body = %q, want backoff's numbered source only", out)
		}
	}
	if !found {
		t.Fatal("the implementer has no code_definition tool")
	}
}
