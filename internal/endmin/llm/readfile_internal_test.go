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
