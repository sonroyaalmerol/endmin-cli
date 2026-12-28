package fstools

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func BenchmarkGrepCollectorFile(b *testing.B) {
	padding := bytes.Repeat([]byte("a"), 1000)
	data := make([]byte, 0, 1<<20)
	for i := 0; i < 1024; i++ {
		if i%128 == 64 {
			data = append(data, "needle"...)
			data = append(data, padding[:len(padding)-len("needle")]...)
		} else {
			data = append(data, padding...)
		}
		data = append(data, '\n')
	}
	pattern := regexp.MustCompile("needle")
	want := &grepCollector{pattern: pattern, limit: 100}
	want.file("f.txt", bytes.NewReader(data))
	rendered := append([]byte(nil), want.out...)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		collector := &grepCollector{pattern: pattern, limit: 100}
		collector.file("f.txt", bytes.NewReader(data))
		if !bytes.Equal(collector.out, rendered) {
			b.Fatal("streamed collector output changed during benchmark")
		}
	}
}

func BenchmarkReadFileContent(b *testing.B) {
	for _, tc := range []struct {
		name  string
		text  string
		limit int
	}{
		{"shortLines", strings.Repeat("a line of source\n", 1000), 2000},
		{"smallRange", strings.Repeat("a line of source\n", 5000), 5},
		{"longLine", strings.Repeat("x", 100000), 2000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			args := readFileArgs{Offset: 1, Limit: tc.limit}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := readFileContent(strings.NewReader(tc.text), int64(len(tc.text)), args); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
