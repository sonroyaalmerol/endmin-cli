package llm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFileBoundsANewlineFreeFile(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	content := strings.Repeat("q", 3<<20)
	if err := os.WriteFile(filepath.Join(root, "long.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, ReadFileToolName, `{"path":"long.txt"}`)
	if len(out) > maxReadFileOutputBytes+512 {
		t.Fatalf("output = %d bytes", len(out))
	}
	if strings.Contains(out, strings.Repeat("q", maxReadFileLineBytes+1)) {
		t.Fatal("the line was not clipped")
	}
	if !strings.Contains(out, "truncated: line-width]") {
		t.Fatalf("footer = %q", out[len(out)-160:])
	}
	if !strings.Contains(out, "of 1 ") {
		t.Fatalf("footer = %q", out[len(out)-160:])
	}
}

func TestReadFileStopsScanningMidLine(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	content := strings.Repeat("r", maxReadFileScanBytes+(1<<20))
	if err := os.WriteFile(filepath.Join(root, "huge.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, ReadFileToolName, `{"path":"huge.txt"}`)
	if !strings.Contains(out, "of ≥1 ") {
		t.Fatalf("footer = %q", out[len(out)-160:])
	}
	if !strings.Contains(out, "truncated: line-width]") {
		t.Fatalf("footer = %q", out[len(out)-160:])
	}
}

// readContent drives readFileContent directly so the footer and truncation
// decisions can be asserted without going through a workspace on disk.
func readContent(t *testing.T, content string, size int64, args readFileArgs) string {
	t.Helper()
	out, err := readFileContent(strings.NewReader(content), size, args)
	if err != nil {
		t.Fatalf("readFileContent: %v", err)
	}
	return out
}

// footerOf returns the last line of a readFileContent result, which is the
// lines and bytes footer.
func footerOf(out string) string {
	if index := strings.LastIndex(out, "\n"); index >= 0 {
		return out[index+1:]
	}
	return out
}

func TestReadFileContentEmptyBodyPrintsOnlyTheFooter(t *testing.T) {
	out := readContent(t, "", 0, readFileArgs{Offset: 1, Limit: 10})
	if want := "[lines 0 of 0 | bytes shown 0 of 0 | truncated: none]"; out != want {
		t.Fatalf("output = %q, want %q", out, want)
	}
	if strings.HasPrefix(out, "\n") {
		t.Fatalf("an empty body must not emit a leading newline: %q", out)
	}
}

func TestReadFileContentOffsetPastEOFPrintsAZeroSpan(t *testing.T) {
	out := readContent(t, "a\nb\n", 4, readFileArgs{Offset: 5, Limit: 10})
	// The range would read as "5-0" without the guard, so the footer reports the
	// empty span as a plain zero.
	if want := "[lines 0 of 2 | bytes shown 0 of 4 | truncated: none]"; out != want {
		t.Fatalf("output = %q, want %q", out, want)
	}
}

func TestReadFileContentUnknownSizeReportsBytesRead(t *testing.T) {
	out := readContent(t, "abc\n", -1, readFileArgs{Offset: 1, Limit: 10})
	if footer := footerOf(out); !strings.Contains(footer, "bytes shown 3 of 4") {
		t.Fatalf("footer = %q, want the 3 of 4 bytes actually read", footer)
	}
}

func TestReadFileContentStripsCarriageReturns(t *testing.T) {
	out := readContent(t, "foo\r\nbar\r\n", 10, readFileArgs{Offset: 1, Limit: 10})
	body := strings.TrimSuffix(out, "\n"+footerOf(out))
	if strings.Contains(body, "\r") {
		t.Fatalf("body = %q, want the carriage returns stripped", body)
	}
	if want := "     1\tfoo\n     2\tbar"; body != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
	if footer := footerOf(out); !strings.Contains(footer, "bytes shown 6 of 10") {
		t.Fatalf("footer = %q, want 6 bytes of line content", footer)
	}
}

func TestReadFileContentPrefersTheLineReasonOverLineWidth(t *testing.T) {
	long := strings.Repeat("a", maxReadFileLineBytes+10)
	content := long + "\nsecond\n"
	// Limit 1 caps the output before the byte budget fills, so the leftover lines
	// are what truncate the read even though line 1 was also width clipped.
	out := readContent(t, content, int64(len(content)), readFileArgs{Offset: 1, Limit: 1})
	footer := footerOf(out)
	if !strings.Contains(footer, "truncated: lines]") {
		t.Fatalf("footer = %q, want the lines reason", footer)
	}
	if !strings.Contains(footer, "of 2 ") || !strings.Contains(footer, "lines 1-1 of 2") {
		t.Fatalf("footer = %q, want the full line count", footer)
	}
	if !strings.Contains(out, long[:maxReadFileLineBytes]) {
		t.Fatal("the first line was not rendered up to the width cap")
	}
	// The width cap still applies to the rendered line, it just does not decide
	// the truncation reason.
	if strings.Contains(out, long) {
		t.Fatal("the first line was not width clipped")
	}
}

func TestReadFileContentPrefersTheByteReasonAndMarksAScanCutOff(t *testing.T) {
	// Every line sits at the width cap, so each one costs the budget about 2 KiB
	// and the 48 KiB budget runs out long before the 60 available lines do.
	line := strings.Repeat("b", maxReadFileLineBytes)
	var builder strings.Builder
	for range 60 {
		builder.WriteString(line)
		builder.WriteString("\n")
	}
	content := builder.String()
	if len(content) <= maxReadFileOutputBytes {
		t.Fatalf("input = %d bytes, want more than the %d-byte output budget", len(content), maxReadFileOutputBytes)
	}
	out := readContent(t, content, int64(len(content)), readFileArgs{Offset: 1, Limit: 30})
	footer := footerOf(out)
	if !strings.Contains(footer, "truncated: bytes]") {
		t.Fatalf("footer = %q, want the bytes reason to win over line-width and lines", footer)
	}
	// The scan stopped early, so the line total is a lower bound rather than a
	// number the read never verified.
	if !strings.Contains(footer, "of ≥") {
		t.Fatalf("footer = %q, want a ≥ marker on the line total", footer)
	}
	if len(out) > maxReadFileOutputBytes+maxReadFileLineBytes {
		t.Fatalf("output = %d bytes, want it bounded by the budget", len(out))
	}
}

func TestReadFileCountsBytesAcrossFragments(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	if err := os.WriteFile(filepath.Join(root, "lines.txt"), []byte("a\nbb\nccc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, ReadFileToolName, `{"path":"lines.txt"}`)
	if !strings.Contains(out, "[lines 1-3 of 3 | bytes shown 6 of 9 | truncated: none]") {
		t.Fatalf("footer = %q", out)
	}
}
