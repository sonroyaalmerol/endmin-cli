package daemon

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func BenchmarkJoinStream(b *testing.B) {
	patches := make([]view.Patch, 1024)
	for i := range patches {
		patches[i] = view.Patch{Op: view.Grow, ID: "a", Text: "fragment"}
	}
	work := make([]view.Patch, len(patches))
	for b.Loop() {
		copy(work, patches)
		join(work)
	}
}

func TestJoinAdjacentGrowth(t *testing.T) {
	t.Parallel()
	patches := []view.Patch{{Op: view.Grow, ID: "a", Text: "a"}, {Op: view.Grow, ID: "a", Text: "b"}, {Op: view.Grow, ID: "b", Text: "c"}, {ID: "b", Text: "d"}, {Op: view.Grow, ID: "b", Text: "e"}}
	got := join(patches)
	if len(got) != 4 || got[0].Text != "ab" || got[1].Text != "c" || got[2].Text != "d" || got[3].Text != "e" {
		t.Fatalf("joined patches = %+v", got)
	}
}
