package toolloop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
)

var grepSearchSink string

var editFileSink string

var resolveSink string

func BenchmarkWorkspaceResolve(b *testing.B) {
	root := b.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dir"), 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dir", "file.txt"), nil, 0o644); err != nil {
		b.Fatal(err)
	}
	w := workspace{root: root}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resolved, err := w.resolve(context.Background(), "dir/file.txt", true)
		if err != nil {
			b.Fatal(err)
		}
		resolveSink = resolved
	}
}

func benchmarkEditFile(b *testing.B, eol string) {
	root := b.TempDir()
	path := filepath.Join(root, "file.txt")
	var body strings.Builder
	for i := 0; i < 512; i++ {
		if i == 256 {
			body.WriteString("needle one")
		} else {
			body.WriteString(strings.Repeat("x", 63))
		}
		body.WriteString(eol)
	}
	if err := os.WriteFile(path, []byte(body.String()), 0o644); err != nil {
		b.Fatal(err)
	}
	tool := editFileTool(workspace{root: root})
	args := [2]json.RawMessage{
		json.RawMessage(`{"path":"file.txt","old":"needle one","new":"needle two"}`),
		json.RawMessage(`{"path":"file.txt","old":"needle two","new":"needle one"}`),
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := tool.Run(context.Background(), args[i%2])
		if err != nil {
			b.Fatal(err)
		}
		editFileSink = out
	}
}

func BenchmarkEditFileLF(b *testing.B) {
	benchmarkEditFile(b, "\n")
}

func BenchmarkEditFileCRLF(b *testing.B) {
	benchmarkEditFile(b, "\r\n")
}

func BenchmarkGrepSearchTool(b *testing.B) {
	root := b.TempDir()
	filler := strings.Repeat("filler line of text that will not match anything at all\n", 182)
	for dir := 0; dir < 3; dir++ {
		sub := filepath.Join(root, string(rune('a'+dir)))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			b.Fatal(err)
		}
		for file := 0; file < 10; file++ {
			body := filler + "needle found on this line\n" + filler
			path := filepath.Join(sub, "file"+string(rune('0'+file))+".txt")
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	tool := grepSearchTool(workspace{root: root})
	args := json.RawMessage(`{"pattern":"needle","limit":100}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := tool.Run(context.Background(), args)
		if err != nil {
			b.Fatal(err)
		}
		grepSearchSink = out
	}
}

func BenchmarkWorkerRead(b *testing.B) {
	root := b.TempDir()
	text := strings.Repeat("func Run(ctx context.Context) error { return nil }\n", 700)
	if err := os.WriteFile(filepath.Join(root, "source.go"), []byte(text), 0600); err != nil {
		b.Fatal(err)
	}
	ctx := edit.With(b.Context(), edit.New())
	tool := readFileTool(workspace{root: root})
	args := json.RawMessage(`{"path":"source.go","offset":81,"limit":160}`)
	b.ReportAllocs()
	var out string
	for b.Loop() {
		var err error
		out, err = tool.Run(ctx, args)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(out)), "bytes/result")
}
