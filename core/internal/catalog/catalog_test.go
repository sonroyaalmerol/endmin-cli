package catalog

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func BenchmarkTypes(b *testing.B) {
	b.Setenv("HOME", b.TempDir())
	cwd := b.TempDir()
	build := func(declared, drivers []adapter.Type) []adapter.Type {
		return append([]adapter.Type{{Name: "home"}}, declared...)
	}
	if res := Types(cwd, build); res.Project {
		b.Fatal("empty workspace reported as a project catalog")
	}
	b.ReportAllocs()
	for b.Loop() {
		Types(cwd, build)
	}
}
