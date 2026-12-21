package execrun

import (
	"strings"
	"testing"
)

func TestPumpLinesChunksLongLineWithoutLosingBytes(t *testing.T) {
	long := strings.Repeat("abcde", (400<<10)/5)
	var lines []string
	pumpLines(strings.NewReader("head\n"+long+"\n"+"tail"), &streamState{}, func(line string) {
		lines = append(lines, line)
	})
	if len(lines) < 3 || lines[0] != "head" || lines[len(lines)-1] != "tail" {
		t.Fatalf("lines = %q, want head first, chunks of the long line, and tail last", lines)
	}
	chunks := lines[1 : len(lines)-1]
	reassembled := strings.Join(chunks, "")
	if reassembled != long {
		t.Fatalf("reassembled %d bytes, want %d bytes without loss", len(reassembled), len(long))
	}
	for _, chunk := range chunks[:len(chunks)-1] {
		if len(chunk) != maxPendingLine {
			t.Fatalf("chunk = %d bytes, want %d", len(chunk), maxPendingLine)
		}
	}
	if last := chunks[len(chunks)-1]; len(last) == 0 || len(last) > maxPendingLine {
		t.Fatalf("last chunk = %d bytes, want between 1 and %d", len(last), maxPendingLine)
	}
}
