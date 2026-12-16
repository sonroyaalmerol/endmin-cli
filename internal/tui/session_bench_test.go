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
	if b, ok := t.(*testing.B); ok {
		b.ReportMetric(float64(after.HeapAlloc-min(after.HeapAlloc, before.HeapAlloc))/1024, "live-KB")
	}
}
