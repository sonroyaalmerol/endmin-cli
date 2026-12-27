package projectcheck

import (
	"strings"
	"testing"
)

func BenchmarkReadGoTests(b *testing.B) {
	stream := strings.Repeat(`{"Action":"run","Package":"pkg","Test":"TestVerbose"}
{"Action":"output","Package":"pkg","Test":"TestVerbose","Output":"diagnostic output from test case\n"}
{"Action":"pass","Package":"pkg","Test":"TestVerbose"}
`, 1000)
	b.ReportAllocs()
	b.SetBytes(int64(len(stream)))
	for b.Loop() {
		result := Result{Complete: true}
		result.ReadGoTests(stream)
	}
}
