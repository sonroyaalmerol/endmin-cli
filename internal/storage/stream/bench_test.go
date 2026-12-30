package stream_test

import (
	"bytes"
	"io"
	"math"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
)

func BenchmarkStream(b *testing.B) {
	log, err := stream.Open(b.TempDir())
	must.OK(b, err)
	b.Cleanup(func() {
		if err := log.Close(); err != nil {
			b.Error(err)
		}
	})
	event := append(bytes.Repeat([]byte(`{"type":"message","text":"some words of an answer"}`), 40), '\n')
	add := func(id stream.ID) {
		if err := log.Update(func(w stream.Writer) error {
			_, err := w.Append(id, event, time.Unix(1, 0))
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
	b.Run("append", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(event)))
		for b.Loop() {
			add(stream.ID{Family: "test", Key: "append"})
		}
	})
	const events = 2000
	for range events {
		add(subject)
	}
	b.Run("read", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(events * len(event)))
		for b.Loop() {
			content, err := log.Reader(subject, math.MaxInt64)
			must.OK(b, err)
			if n, err := io.Copy(io.Discard, content); err != nil || n != int64(events*len(event)) {
				b.Fatal(n, err)
			}
		}
	})
}
