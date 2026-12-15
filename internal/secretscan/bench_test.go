package secretscan

import (
	"strings"
	"testing"
)

// BenchmarkScanClean is the common case: a tool result without any secret.
func BenchmarkScanClean(b *testing.B) {
	text := strings.Repeat("func (h *Host) key(name string) string { return h.names[name] } // a line of code\nplain output line 42 with nothing of note in it at all\n", 400)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		if found := Scan("read_file host.go", text); len(found) != 0 {
			b.Fatal(found)
		}
	}
}
