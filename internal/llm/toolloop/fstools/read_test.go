package fstools

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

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

func TestReadFileContentUnknownSizeReportsBytesRead(t *testing.T) {
	out := readContent(t, "abc\n", -1, readFileArgs{Offset: 1, Limit: 10})
	if footer := footerOf(out); !strings.Contains(footer, "bytes shown 3 of 4") {
		t.Fatalf("footer = %q, want the 3 of 4 bytes actually read", footer)
	}
}
func TestGrepCollectorFileEmptyInputHasNoMatches(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile(".*"), limit: 100}
	c.file("f.txt", bytes.NewReader(nil))
	if len(c.out) != 0 || c.files != 0 || c.matches != 0 {
		t.Fatalf("empty input produced out=%q files=%d matches=%d, want no output and zero counts", c.out, c.files, c.matches)
	}
}

func TestGrepCollectorFileDropsTrailingEmptyLine(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("^$"), limit: 100}
	c.file("f.txt", bytes.NewReader([]byte("a\n")))
	if len(c.out) != 0 || c.matches != 0 {
		t.Fatalf("trailing newline produced out=%q matches=%d, want the empty line after the final newline dropped", c.out, c.matches)
	}
}

func TestGrepCollectorFileLoneNewlineIsOneEmptyLine(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("^$"), limit: 100}
	c.file("f.txt", bytes.NewReader([]byte("\n")))
	want := "f.txt:1:\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q for a single empty line", c.out, want)
	}
}

func TestGrepCollectorFileMatchesCRLFLinesWithoutCarriageReturn(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle$"), limit: 100}
	c.file("f.txt", bytes.NewReader([]byte("first\r\nneedle\r\nlast\r\n")))
	want := "f.txt:2:needle\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q with the trailing carriage return trimmed from match and output", c.out, want)
	}
}

func TestGrepCollectorFileMatchesLineBytesBeyondOutputClip(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle"), limit: 100}
	data := strings.Repeat("a", maxGrepSearchLine+50) + "needle\n"
	c.file("f.txt", bytes.NewReader([]byte(data)))
	want := "f.txt:1:" + strings.Repeat("a", maxGrepSearchLine) + "\n"
	if c.matches != 1 || string(c.out) != want {
		t.Fatalf("matches=%d out=%q, want %q with the match past byte %d of the line found", c.matches, c.out, want, maxGrepSearchLine)
	}
}

func TestGrepCollectorFileClipsLongMatchedLineOutput(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle"), limit: 100}
	data := strings.Repeat("a", maxGrepSearchLine+50) + "needle\n"
	c.file("f.txt", bytes.NewReader([]byte(data)))
	want := "f.txt:1:" + strings.Repeat("a", maxGrepSearchLine) + "\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q with the matched line clipped to %d bytes", c.out, want, maxGrepSearchLine)
	}
}

func TestGrepCollectorFileMergesContextSpans(t *testing.T) {
	lines := []string{"zero", "needle one", "two", "three", "needle two", "five", "six", "seven", "needle three"}
	c := &grepCollector{pattern: regexp.MustCompile("needle"), context: 1, limit: 100}
	c.file("f.txt", bytes.NewReader([]byte(strings.Join(lines, "\n")+"\n")))
	want := strings.Join([]string{
		"f.txt-1-zero",
		"f.txt:2:needle one",
		"f.txt-3-two",
		"f.txt-4-three",
		"f.txt:5:needle two",
		"f.txt-6-five",
		"--",
		"f.txt-8-seven",
		"f.txt:9:needle three",
	}, "\n") + "\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q with adjacent context merged and a separator between spans", c.out, want)
	}
}

func TestGrepCollectorFileEmitsPostContextAfterLimitHit(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle"), context: 1, limit: 1}
	c.file("f.txt", bytes.NewReader([]byte("needle\nafter\ntail\n")))
	want := "f.txt:1:needle\nf.txt-2-after\n"
	if string(c.out) != want || c.matches != 1 || c.files != 1 {
		t.Fatalf("out=%q matches=%d files=%d, want %q and one match in one file", c.out, c.matches, c.files, want)
	}
}

func TestGrepCollectorFileSeparatesSpansAcrossFiles(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle"), limit: 100}
	c.file("a.txt", bytes.NewReader([]byte("needle\n")))
	c.file("b.txt", bytes.NewReader([]byte("needle\n")))
	want := "a.txt:1:needle\n--\nb.txt:1:needle\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q with a separator between the spans of two files", c.out, want)
	}
}

func TestReadFileWidthExcludesLineEnding(t *testing.T) {
	for _, ending := range []string{"", "\n", "\r\n"} {
		body := strings.Repeat("x", MaxReadFileLineBytes) + ending
		out := readContent(t, body, int64(len(body)), readFileArgs{Offset: 1, Limit: 1})
		if !strings.HasSuffix(out, "truncated: none]") {
			t.Fatalf("exact width with %q: %s", ending, footerOf(out))
		}
	}
}

func TestGrepCollectorAcrossReaderBoundary(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle[0-9]"), limit: 100}
	data := strings.Repeat("a\n", 32767) + "needle1\r\n" + strings.Repeat("b", 70000) + "needle2\nneedle3"
	c.file("f", strings.NewReader(data))
	want := "f:32768:needle1\nf:32769:" + strings.Repeat("b", maxGrepSearchLine) + "\nf:32770:needle3\n"
	if string(c.out) != want {
		t.Fatalf("output = %q, want %q", c.out, want)
	}
}

func TestReadFileCountsSkippedLinesAcrossBuffers(t *testing.T) {
	data := strings.Repeat("abc\r\n", 30000) + "end"
	out := readContent(t, data, -1, readFileArgs{Offset: 1, Limit: 1})
	want := "[lines 1-1 of 30001 | bytes shown 3 of 150003 | truncated: lines | read on with offset 2]"
	must.Equal(t, footerOf(out), want)
}
