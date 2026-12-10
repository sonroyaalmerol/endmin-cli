package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/raceflag"
)

func skipAllocProofUnderRace(t *testing.T) {
	t.Helper()
	if raceflag.Enabled {
		t.Skip("sync.Pool is unreliable under -race")
	}
}

func stringWithin(outer, inner string) bool {
	if len(outer) == 0 || len(inner) == 0 {
		return false
	}
	start := uintptr(unsafe.Pointer(unsafe.StringData(outer)))
	end := start + uintptr(len(outer))
	pos := uintptr(unsafe.Pointer(unsafe.StringData(inner)))
	return pos >= start && pos+uintptr(len(inner)) <= end
}

func TestZeroCopyReadTextFile(t *testing.T) {
	skipAllocProofUnderRace(t)
	rt, session := newBenchRuntime(t)
	content := writeBenchFile(t, session, 1<<20)
	size := int64(len(content))
	ctx := context.Background()
	fullReq := acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt"}
	full, err := rt.readTextFile(ctx, fullReq)
	if err != nil {
		t.Fatal(err)
	}
	if full.Content != string(content) {
		t.Fatal("full read content mismatch")
	}
	fullResult := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := rt.readTextFile(ctx, fullReq); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := fullResult.AllocedBytesPerOp(); got >= size*5/4 {
		t.Fatalf("full read allocated %d bytes per op, want < %d", got, size*5/4)
	}

	line, limit := 2, 1<<30
	slicedReq := acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt", Line: &line, Limit: &limit}
	sliced, err := rt.readTextFile(ctx, slicedReq)
	if err != nil {
		t.Fatal(err)
	}
	direct := sliceLines(full.Content, &line, &limit)
	if sliced.Content != direct {
		t.Fatal("line read content mismatch")
	}
	if !stringWithin(full.Content, direct) {
		t.Fatal("sliceLines copied instead of sharing the content buffer")
	}
	slicedResult := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := rt.readTextFile(ctx, slicedReq); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := slicedResult.AllocedBytesPerOp(); got >= size*5/4 {
		t.Fatalf("line read allocated %d bytes per op, want < %d", got, size*5/4)
	}
}

func TestZeroCopyWriteTextFile(t *testing.T) {
	skipAllocProofUnderRace(t)
	rt, session := newBenchRuntime(t)
	content := strings.Repeat("x", 1<<20)
	req := acp.WriteTextFileParams{SessionID: session.ID(), Path: "large.txt", Content: content}
	ctx := context.Background()
	if err := rt.writeTextFile(ctx, req); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(session.Cwd(), "large.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written, []byte(content)) {
		t.Fatal("written content mismatch")
	}
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := rt.writeTextFile(ctx, req); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := result.AllocedBytesPerOp(); got >= 64<<10 {
		t.Fatalf("writeTextFile allocated %d bytes per op, want < %d", got, 64<<10)
	}
}
