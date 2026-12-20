package coding_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func BenchmarkScoutSource(b *testing.B) {
	root := b.TempDir()
	for i := range 50 {
		dir := filepath.Join(root, fmt.Sprintf("pkg%d", i))
		if err := os.Mkdir(dir, 0700); err != nil {
			b.Fatal(err)
		}
		for j := range 20 {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file%d.go", j)), []byte("package example"), 0600); err != nil {
				b.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(root, "large.go"), []byte(strings.Repeat("// a line\n", 40000)), 0600); err != nil {
		b.Fatal(err)
	}
	b.Run("ScopedSearch", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			got, err := coding.ScoutSearch(b.Context(), root, "example", "pkg49/file19.go")
			if err != nil || !strings.Contains(got, "package example") {
				b.Fatal(got, err)
			}
		}
	})
	b.Run("ReadRange", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			got, err := coding.ScoutRead(b.Context(), root, "large.go", 20000, 10)
			if err != nil || !strings.Contains(got, "20009:") {
				b.Fatal(got, err)
			}
		}
	})
}
