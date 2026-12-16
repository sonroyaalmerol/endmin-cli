package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

type workspaceHandler struct{ tools map[string]llm.Tool }

func (h workspaceHandler) Tools() []llm.MCPTool { return nil }

func (h workspaceHandler) Parallel(string) bool { return true }

func (h workspaceHandler) Call(ctx context.Context, name string, args json.RawMessage, _ func(string)) (llm.MCPResult, error) {
	text, _, err := h.tools[name].Call(ctx, args)
	return llm.MCPResult{Text: text}, err
}

func benchConn(b *testing.B) *llm.MCPConn {
	b.Helper()
	root := b.TempDir()
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(strings.Repeat("a line of source\n", 1000)), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	tools, err := llm.WorkspaceTools(root)
	if err != nil {
		b.Fatal(err)
	}
	handler := workspaceHandler{map[string]llm.Tool{}}
	for _, tool := range tools {
		handler.tools[tool.Name] = tool
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var serving sync.WaitGroup
	serving.Go(func() { _ = llm.MCPServe(b.Context(), inR, outW, handler, llm.MCPServerInfo{}) })
	conn := llm.NewMCPConn(b.Context(), outR, inW, llm.MCPServerInfo{})
	b.Cleanup(func() { _ = conn.Close(); serving.Wait() })
	return conn
}

func BenchmarkOneCall(b *testing.B) {
	conn := benchConn(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := conn.CallTool(b.Context(), llm.ReadFileToolName, json.RawMessage(`{"path":"a"}`)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEightReads(b *testing.B) {
	args := [8]json.RawMessage{}
	for i := range args {
		args[i] = json.RawMessage(`{"path":"` + string(rune('a'+i)) + `"}`)
	}
	for name, parallel := range map[string]bool{"serial": false, "parallel": true} {
		b.Run(name, func(b *testing.B) {
			conn := benchConn(b)
			b.ReportAllocs()
			for b.Loop() {
				llm.RunCalls(len(args), func(int) bool { return parallel }, func(i int) bool {
					if _, err := conn.CallTool(b.Context(), llm.ReadFileToolName, args[i]); err != nil {
						b.Error(err)
					}
					return true
				})
			}
		})
	}
}

func BenchmarkRunCallsAlone(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		llm.RunCalls(1, func(int) bool { return true }, func(int) bool { return true })
	}
}
