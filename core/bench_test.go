package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// BenchmarkBridgeReadFile is what a model's read_file costs the harness,
// in process: the bridge handler with its gate, memory and steering, and
// the tool itself.
func BenchmarkBridgeReadFile(b *testing.B) {
	f := memoryFixture(b)
	f.host.setEntries(stageEntries(coding.StageExecute))
	if _, err := f.host.NewSession(b.Context(), coding.NewSessionSpec{Entries: stageEntries(coding.StageExecute)}); err != nil {
		b.Fatal(err)
	}
	f.host.SetActive([]string{llm.ReadFileToolName, "read"})
	var source strings.Builder
	for i := range 400 {
		source.WriteString("func handler")
		source.WriteString(strings.Repeat("x", i%40))
		source.WriteString("() error { return nil }\n")
	}
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "main.go"), []byte(source.String()), 0o600); err != nil {
		b.Fatal(err)
	}
	handler := f.host.toolHandler()
	args := json.RawMessage(`{"path":"main.go"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := handler.Call(b.Context(), llm.ReadFileToolName, args, nil)
		if err != nil || result.IsError {
			b.Fatalf("%v %s", err, result.Text)
		}
	}
}
