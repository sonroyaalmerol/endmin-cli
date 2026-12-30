package rfc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

// TestCorpus parses every RFC text in $RFC_CORPUS and checks that each entry
// of a table of contents was found in the text.
func TestCorpus(t *testing.T) {
	dir := os.Getenv("RFC_CORPUS")
	if dir == "" {
		t.Skip("RFC_CORPUS is not set")
	}
	files, err := filepath.Glob(filepath.Join(dir, "rfc*.txt"))
	must.OK(t, err)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		must.OK(t, err)
		n, _ := Number(strings.TrimSuffix(filepath.Base(file), ".txt"))
		d := Parse(n, raw)
		entries, _ := d.contents()
		found := 0
		for _, s := range d.Sections {
			if s.Number != "" || s.Title != "" {
				found++
			}
		}
		if bytesContain(d.text, "\f") {
			t.Errorf("RFC %d: a page feed is left", n)
		}
		t.Logf("RFC %5d: %3d entries, %3d sections, contents %v", n, len(entries), found, d.FromContents)
		if len(entries) > 0 {
			missing := missingEntries(d, entries)
			if len(missing)*10 > len(entries) {
				t.Errorf("RFC %d: not found: %q", n, missing)
			}
		}
	}
}

func bytesContain(b []byte, s string) bool { return strings.Contains(string(b), s) }

func missingEntries(d *Document, entries []entry) []string {
	var missing []string
	for _, e := range entries {
		ok := false
		for _, s := range d.Sections {
			if s.Number == e.number && (e.number != "" || strings.TrimPrefix(key(s.Title), "the ") == key(e.title)) {
				ok = true
				break
			}
		}
		if !ok {
			missing = append(missing, strings.TrimSpace(e.number+" "+e.title))
		}
	}
	return missing
}
