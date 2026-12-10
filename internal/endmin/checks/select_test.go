package checks_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/codegraph"
)

func TestImpactedNarrowsGoTests(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "codegraph", "testdata", "fixmod")
	graph, err := codegraph.Build(context.Background(), root, codegraph.Options{})
	if err != nil {
		t.Fatal(err)
	}
	run, err := graph.Definition("fixmod/a.Run")
	if err != nil {
		t.Fatal(err)
	}
	diff := fmt.Sprintf("+++ b/a/a.go\n@@ -%d,1 +%d,1 @@\n-old\n+new\n", run.Line, run.Line)
	list := []checks.Check{{Name: "go-test", Kind: checks.KindTest, Argv: []string{"go", "test", "-json", "-count=1", "./..."}}}
	narrowed := checks.Impacted(graph, diff, list)
	if len(narrowed) != 1 {
		t.Fatalf("checks = %+v", narrowed)
	}
	argv := strings.Join(narrowed[0].Argv, " ")
	if !strings.Contains(argv, "-run ^(TestRun)$") || !strings.Contains(argv, "./a") {
		t.Fatalf("argv = %q", argv)
	}
	if unchanged := checks.Impacted(graph, "", list); !slices.Equal(unchanged[0].Argv, list[0].Argv) {
		t.Fatalf("empty diff narrowed the checks: %v", unchanged[0].Argv)
	}
}
