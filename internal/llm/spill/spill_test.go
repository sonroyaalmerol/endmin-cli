package spill_test

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
)

func TestACutSavesTheWholeTextAndSaysWhere(t *testing.T) {
	spill.Use(spill.Dir(t.TempDir()))
	for _, text := range []string{strings.Repeat("字", 30000), strings.Repeat("😀", 20000), strings.Repeat("x\n", 40000)} {
		clipped := spill.Clip(text, 32<<10)
		if len(clipped) > 32<<10 || !utf8.ValidString(clipped) {
			t.Fatalf("clipped to %d bytes, valid UTF-8 %v", len(clipped), utf8.ValidString(clipped))
		}
		_, rest, ok := strings.Cut(clipped, "is saved at `")
		path, _, _ := strings.Cut(rest, "`")
		if !ok || !spill.Readable(path) {
			t.Fatalf("the cut names no readable file: %q", clipped[:min(len(clipped), 200)])
		}
		saved, err := os.ReadFile(path)
		if err != nil || string(saved) != text {
			t.Fatalf("saved %d bytes of %d: %v", len(saved), len(text), err)
		}
	}
}

func TestClipNeverLengthensAText(t *testing.T) {
	spill.Use(spill.Dir(t.TempDir()))
	if got := spill.Clip("short", 100); got != "short" {
		t.Fatalf("a text in its limit changed: %q", got)
	}
	if got := spill.Clip(strings.Repeat("a", 50), 10); got != strings.Repeat("a", 50) {
		t.Fatalf("a text shorter than the note grew: %q", got)
	}
}

func TestOnlySavedTextsAreReadable(t *testing.T) {
	dir := t.TempDir()
	spill.Use(spill.Dir(dir))
	if spill.Readable("/etc/passwd") || spill.Readable("relative.txt") {
		t.Fatal("a path outside the store is readable")
	}
}
