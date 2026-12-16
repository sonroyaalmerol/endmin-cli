package tui

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// BenchmarkLongSession streams 15 replies of 12 KiB each, 48 bytes a token,
// drawing a frame per token: about 3,800 frames, one session per op. Run it
// with -benchtime=1x; it reports the heap left live after the session.
func BenchmarkLongSession(b *testing.B) {
	for b.Loop() {
		longSession(b)
	}
}

func longSession(t testing.TB) {
	var b strings.Builder
	for i := 0; b.Len() < 12<<10; i++ {
		fmt.Fprintf(&b, "## Section %d\n\nSome markdown body with **bold** and `code` in paragraph %d.\n\n", i, i)
	}
	text := b.String()
	m, _, _ := newTestApp(t)
	m.ui.resize(120)
	m.ui.height = 40
	m.ui.relayout()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for reply := 0; reply < 15; reply++ {
		for i := 0; i+48 <= len(text); i += 48 {
			m.ui.handleEvent(messageChunk(text[i : i+48]))
			m.ui.tr.RevealAll()
			_ = m.View()
		}
		m.ui.tr.FinishTurn()
		m.ui.commitCmd()
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(m) // or the collector takes it before it is measured
	if b, ok := t.(*testing.B); ok {
		b.ReportMetric(float64(after.HeapAlloc-min(after.HeapAlloc, before.HeapAlloc))/1024, "live-KB")
	}
}

// What a token and a frame may cost. The limits are a little above what they
// do: a change that goes over one copies or renders what it need not.
func TestDrawingStaysCheap(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector multiplies what memory is used")
	}
	for _, limit := range []struct {
		name   string
		bench  func(*testing.B)
		allocs int64
		bytes  int64
	}{
		{"a token", BenchmarkChunkEvent, 3, 256},
		{"a frame", BenchmarkFrame, 1000, 130 << 10},
		{"streaming 8 KB", BenchmarkStream8K, 950, 140 << 10},
	} {
		got := testing.Benchmark(limit.bench)
		if got.AllocsPerOp() > limit.allocs || got.AllocedBytesPerOp() > limit.bytes {
			t.Errorf("%s costs %d allocations and %d bytes, more than %d and %d", limit.name, got.AllocsPerOp(), got.AllocedBytesPerOp(), limit.allocs, limit.bytes)
		}
	}
}
