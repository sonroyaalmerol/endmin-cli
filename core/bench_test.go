package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// BenchmarkBridgeReadFile is what a model's read_file costs the harness,
// in process: the bridge handler with its gate, memory and steering, and
// the tool itself.
func BenchmarkBridgeReadFile(b *testing.B) {
	f := memoryFixture(b)
	f.host.setEntries(stageEntries(workflow.StageExecute))
	if _, err := f.host.NewSession(b.Context(), spec.NewSessionSpec{Entries: stageEntries(workflow.StageExecute)}); err != nil {
		b.Fatal(err)
	}
	f.host.SetActive([]string{toolloop.ReadFileToolName, "read"})
	var source strings.Builder
	for i := range 400 {
		source.WriteString("func handler")
		source.WriteString(strings.Repeat("x", i%40))
		source.WriteString("() error { return nil }\n")
	}
	must.OK(b, os.WriteFile(filepath.Join(f.host.Cwd(), "main.go"), []byte(source.String()), 0o600))
	handler := f.host.toolHandler()
	args := json.RawMessage(`{"path":"main.go"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := handler.Call(b.Context(), toolloop.ReadFileToolName, args, nil)
		if err != nil || result.IsError {
			b.Fatalf("%v %s", err, result.Text)
		}
	}
}

func BenchmarkHostFit(b *testing.B) {
	f := newFixture(b, nil)
	spill.Use(spill.Dir(b.TempDir()))
	for _, tc := range []struct {
		name string
		text string
	}{
		{name: "small", text: strings.Repeat("x", workflow.ReadMorePartBytes)},
		{name: "large", text: strings.Repeat("x", 4*toolloop.MaxToolTextBytes)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			result := mcp.Result{Text: tc.text}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = f.host.fit(b.Context(), "bench", result)
			}
		})
	}
}
