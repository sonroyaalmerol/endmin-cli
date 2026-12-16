package tui

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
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

// BenchmarkLongWorker draws a worker that made 2,000 tool calls, as each tick
// of its spinner does.
func BenchmarkLongWorker(b *testing.B) {
	for _, expanded := range []bool{false, true} {
		b.Run(fmt.Sprintf("expanded=%v", expanded), func(b *testing.B) {
			worker := longWorker(expanded)
			at := time.Unix(2000, 0)
			worker.Render(120)
			b.ReportAllocs()
			for b.Loop() {
				at = at.Add(time.Second)
				worker.Advance(at)
				worker.Render(120)
			}
		})
	}
}

func longWorker(expanded bool) *WorkerItem {
	c := NewChat(testCommon())
	at := time.Unix(1000, 0)
	c.SetOptions(expanded, false)
	for n := range 2000 {
		id := fmt.Sprint(n)
		c.ApplyWorker(workerActivityData{Worker: "w", Label: "implementer", Kind: "tool", ID: id, Name: "read_file", Text: `{"path":"main.go"}`}, at)
		c.ApplyWorker(workerActivityData{Worker: "w", Kind: "result", ID: id, Text: strings.Repeat("a line of the file that was read\n", 20)}, at)
	}
	return c.Items()[0].(*WorkerItem)
}
