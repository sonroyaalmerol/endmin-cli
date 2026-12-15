package workflow_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestImpactedNarrowsGoTests(t *testing.T) {
	t.Parallel()
	root := filepath.Join("testdata", "fixmod")
	graph, err := workflow.BuildCodeGraph(context.Background(), root, workflow.CodeGraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	run, err := graph.Definition("fixmod/a.Run")
	if err != nil {
		t.Fatal(err)
	}
	diff := fmt.Sprintf("+++ b/a/a.go\n@@ -%d,1 +%d,1 @@\n-old\n+new\n", run.Line, run.Line)
	list := []workflow.Check{{Name: "go-test", Kind: workflow.CheckTest, Argv: []string{"go", "test", "-json", "-count=1", "./..."}}}
	narrowed := workflow.ImpactedChecks(graph, diff, list)
	if len(narrowed) != 1 {
		t.Fatalf("checks = %+v", narrowed)
	}
	argv := strings.Join(narrowed[0].Argv, " ")
	if !strings.Contains(argv, "-run ^(TestRun)$") || !strings.Contains(argv, "./a") {
		t.Fatalf("argv = %q", argv)
	}
	if unchanged := workflow.ImpactedChecks(graph, "", list); !slices.Equal(unchanged[0].Argv, list[0].Argv) {
		t.Fatalf("empty diff narrowed the checks: %v", unchanged[0].Argv)
	}
}
