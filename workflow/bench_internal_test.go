package workflow

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
)

func benchInput(size int) json.RawMessage {
	if size == 0 {
		return json.RawMessage(`{"path":"a","n":2,"ok":true}`)
	}
	var buf bytes.Buffer
	buf.WriteString(`{"path":"a","text":"`)
	buf.Write(bytes.Repeat([]byte("a"), size))
	buf.WriteString(`","items":[{"path":"b","line":1}]}`)
	return json.RawMessage(buf.Bytes())
}

func benchInputName(size int) string {
	switch size {
	case 0:
		return "small"
	case 1 << 10:
		return "1KiB"
	case 64 << 10:
		return "64KiB"
	case 1 << 20:
		return "1MiB"
	}
	return strconv.Itoa(size)
}

func BenchmarkDecodeInput(b *testing.B) {
	for _, size := range []int{0, 1 << 10, 64 << 10, 1 << 20} {
		b.Run(benchInputName(size), func(b *testing.B) {
			raw := benchInput(size)
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				if _, err := decodeInput(raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
