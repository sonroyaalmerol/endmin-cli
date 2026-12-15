package workflow_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestDiffCoverage(t *testing.T) {
	t.Parallel()
	root := filepath.Join("testdata", "fixmod")
	graph, err := workflow.BuildCodeGraph(context.Background(), root, workflow.CodeGraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	profile := `mode: atomic
fixmod/a/a.go:19.45,21.2 1 1
fixmod/a/a.go:23.38,23.47 1 1
fixmod/a/a.go:25.21,31.2 2 0
`
	diff := `diff --git a/a/a.go b/a/a.go
--- a/a/a.go
+++ b/a/a.go
@@ -23,1 +23,1 @@
-func helper(n int) int { return n }
+func helper(n int) int { return n + 1 }
@@ -28,1 +28,1 @@
-	total += Alpha{}.Apply()
+	total += Alpha{}.Apply() + Beta{}.Apply()
`
	result := workflow.DiffCoverage(profile, diff, graph)
	if !slices.Contains(result.CoveredLines, "a/a.go:23") {
		t.Fatalf("covered = %v", result.CoveredLines)
	}
	if !slices.Contains(result.UncoveredLines, "a/a.go:28") {
		t.Fatalf("uncovered = %v", result.UncoveredLines)
	}
	if len(result.UncoveredDecls) != 1 || result.UncoveredDecls[0].ID != "fixmod/a.UsePaths" {
		t.Fatalf("uncovered decls = %+v", result.UncoveredDecls)
	}
}

func TestDiffCoverageIgnoresOtherFiles(t *testing.T) {
	t.Parallel()
	root := filepath.Join("testdata", "fixmod")
	graph, err := workflow.BuildCodeGraph(context.Background(), root, workflow.CodeGraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	profile := "mode: atomic\nfmt/print.go:10.1,12.2 1 0\n"
	result := workflow.DiffCoverage(profile, "+++ b/a/a.go\n@@ -20,1 +20,1 @@\n", graph)
	if len(result.UncoveredLines) != 0 || len(result.UncoveredDecls) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestConsumeCoverageRemovesProfile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(path, []byte("mode: atomic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := workflow.CheckReport{Results: []workflow.CheckResult{{Name: "go-test", Coverage: path}}}
	profile := workflow.ConsumeCoverage(&report)
	if !strings.Contains(profile, "mode: atomic") {
		t.Fatalf("profile = %q", profile)
	}
	if report.Results[0].Coverage != "" {
		t.Fatalf("coverage path = %q", report.Results[0].Coverage)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the temp profile must be removed: %v", err)
	}
}
