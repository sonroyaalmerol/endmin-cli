package codegraph

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestDiffImpact(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)
	run, err := graph.Definition("fixmod/a.Run")
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	diff := fmt.Sprintf(`diff --git a/a/a.go b/a/a.go
index 1111111..2222222 100644
--- a/a/a.go
+++ b/a/a.go
@@ -%d,1 +%d,1 @@
-	return n
+	return n + 1
`, run.Line, run.Line)
	result := graph.DiffImpact(diff)
	if !slices.Contains(names(result.Decls), "Run") {
		t.Fatalf("impact decls = %v", names(result.Decls))
	}
	if !slices.Contains(names(result.Tests), "TestRun") {
		t.Fatalf("impact tests = %v", names(result.Tests))
	}
	if !slices.Contains(result.Packages, "fixmod/a") {
		t.Fatalf("impact packages = %v", result.Packages)
	}
	if formatted := FormatImpact(result); formatted == "" {
		t.Fatal("impact formatted empty")
	}
}

func TestDiffImpactMapsNestedLines(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)
	use, err := graph.Definition("fixmod/a.UsePaths")
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	line := use.Line + 2
	diff := fmt.Sprintf("+++ b/a/a.go\n@@ -%d,2 +%d,2 @@\n-old\n+new\n", line, line)
	result := graph.DiffImpact(diff)
	if !slices.Contains(names(result.Decls), "UsePaths") {
		t.Fatalf("impact decls = %v", names(result.Decls))
	}
}

func TestDiffImpactEmpty(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)
	if result := graph.DiffImpact(""); len(result.Decls) != 0 {
		t.Fatalf("empty diff impact = %v", names(result.Decls))
	}
	if result := graph.DiffImpact("+++ b/missing.go\n@@ -1,1 +1,1 @@\n"); len(result.Decls) != 0 {
		t.Fatalf("missing file impact = %v", names(result.Decls))
	}
}

func TestImpactNamespaces(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)
	result := graph.Impact(nil, []string{"demo.app.Main.run"})
	if !slices.Contains(names(result.Decls), "run") {
		t.Fatalf("impact decls = %v", names(result.Decls))
	}
	if !slices.Contains(result.Namespaces, "demo.app") {
		t.Fatalf("impact namespaces = %v", result.Namespaces)
	}
	if formatted := FormatImpact(result); !strings.Contains(formatted, "namespaces: demo.app") {
		t.Fatalf("formatted impact = %q", formatted)
	}

	goGraph := buildFixture(t)
	goResult := goGraph.Impact(nil, []string{"fixmod/a.Run"})
	if len(goResult.Namespaces) != 0 {
		t.Fatalf("go namespaces = %v", goResult.Namespaces)
	}
	if formatted := FormatImpact(goResult); strings.Contains(formatted, "namespaces:") {
		t.Fatalf("go formatted impact = %q", formatted)
	}
}

func TestImpactReverseClosure(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)
	result := graph.Impact(nil, []string{"fixmod/b.Scale"})
	if !slices.Contains(names(result.Decls), "Outer") {
		t.Fatalf("scale impact = %v", names(result.Decls))
	}
	if !slices.Contains(names(result.Tests), "TestRun") {
		t.Fatalf("scale impact tests = %v", names(result.Tests))
	}
}
