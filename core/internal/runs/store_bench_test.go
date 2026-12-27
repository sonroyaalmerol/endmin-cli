package runs

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
)

const benchEvents = 200

func publishBenchEvents(h *History, bus *pubsub.Bus[Event]) {
	for range benchEvents {
		h.Publish(Event{Type: "note", Data: strings.Repeat("x", 256)}, bus, true)
	}
}

func BenchmarkKeptRunFlush(b *testing.B) {
	log, err := OpenLog(b.TempDir(), "bench", nil)
	if err != nil {
		b.Fatal(err)
	}
	var h History
	bus := pubsub.New[Event](0)
	h.StartLog(log)
	b.ReportAllocs()
	for b.Loop() {
		publishBenchEvents(&h, bus)
		if err := log.Flush(&h, true); err != nil {
			b.Fatal(err)
		}
	}
	if err := log.Close(&h, false); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkKeptRunReplay(b *testing.B) {
	log, err := OpenLog(b.TempDir(), "bench", nil)
	if err != nil {
		b.Fatal(err)
	}
	var h History
	bus := pubsub.New[Event](0)
	h.StartLog(log)
	for range 10 {
		publishBenchEvents(&h, bus)
		if err := log.Flush(&h, true); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := len(h.Replay()); got != 10*benchEvents {
			b.Fatalf("replayed %d events", got)
		}
	}
	if err := log.Close(&h, false); err != nil {
		b.Fatal(err)
	}
}
