package edit_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
)

// An edit whose text is still there, which nearly all are, costs no merge.
func BenchmarkEdit(b *testing.B) {
	var text strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&text, "line %d of the file\n", i)
	}
	was := text.String()
	now := strings.Replace(was, "line 10 of", "row 10 of", 1)
	for name, old := range map[string]string{"as it is": "line 1000 of the file\n", "as it was": "line 10 of the file\nline 11 of the file\n"} {
		b.Run(name, func(b *testing.B) {
			l := edit.New()
			l.Note("f", was)
			b.ReportAllocs()
			b.SetBytes(int64(len(now)))
			for b.Loop() {
				if _, err := l.Edit("f", "f", now, old, "line new\nline 11 of the file\n"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkNoteVersion(b *testing.B) {
	l := edit.New()
	versions := []string{"one", "two", "three", "four"}
	i := 0
	b.ReportAllocs()
	for b.Loop() {
		l.Note("file", versions[i%len(versions)])
		i++
	}
}
