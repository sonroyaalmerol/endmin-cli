package workflow

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func buildFixture(t *testing.T) *CodeGraph {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	graph, err := BuildCodeGraph(context.Background(), "testdata/fixmod", CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return graph
}

func names(decls []Decl) []string {
	out := make([]string, 0, len(decls))
	for _, decl := range decls {
		out = append(out, decl.Name)
	}
	return out
}

func edgeLabel(graph *CodeGraph, from, to string) string {
	for _, edge := range graph.Edges {
		if edge.From == from && edge.To == to {
			return edge.Label
		}
	}
	return ""
}

func TestGraphDeclsAndEdges(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)

	run, err := graph.Definition("fixmod/a.Run")
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	if run.File != "a/a.go" || run.Line <= 0 || run.EndLine < run.Line || run.Kind != DeclFunc {
		t.Fatalf("a.Run = %+v", run)
	}
	helper, err := graph.Definition("helper")
	if err != nil {
		t.Fatalf("definition by bare name: %v", err)
	}
	if helper.ID != "fixmod/a.helper" {
		t.Fatalf("helper = %+v", helper)
	}
	if label := edgeLabel(graph, "fixmod/a.Run", "fixmod/a.helper"); label != EdgeExact {
		t.Fatalf("Run->helper label = %q, want exact", label)
	}
	if label := edgeLabel(graph, "fixmod/a.Run", "fixmod/b.Scale"); label != EdgeExact {
		t.Fatalf("Run->Scale label = %q, want exact", label)
	}
	if label := edgeLabel(graph, "fixmod/a.UsePaths", "fixmod/a.Beta.Apply"); label != EdgeHeuristic {
		t.Fatalf("UsePaths->Beta.Apply label = %q, want heuristic", label)
	}
	if graph.Imports["a/a.go"]["b"] != "fixmod/b" {
		t.Fatalf("a/a.go imports = %v", graph.Imports["a/a.go"])
	}

	test, err := graph.Definition("fixmod/a.TestRun")
	if err != nil {
		t.Fatalf("test definition: %v", err)
	}
	if !test.Test {
		t.Fatalf("TestRun = %+v, want a test decl", test)
	}

	callers, err := graph.Callers("fixmod/a.helper", 1)
	if err != nil {
		t.Fatalf("callers: %v", err)
	}
	if !slices.Contains(names(callers), "Run") {
		t.Fatalf("callers of helper = %v", names(callers))
	}
	callees, err := graph.Callees("fixmod/a.Run", 1)
	if err != nil {
		t.Fatalf("callees: %v", err)
	}
	if !slices.Contains(names(callees), "helper") || !slices.Contains(names(callees), "Scale") {
		t.Fatalf("callees of Run = %v", names(callees))
	}
	deep, err := graph.Callers("fixmod/b.Scale", 2)
	if err != nil {
		t.Fatalf("deep callers: %v", err)
	}
	if !slices.Contains(names(deep), "Run") || !slices.Contains(names(deep), "TestRun") {
		t.Fatalf("depth 2 callers of Scale = %v", names(deep))
	}
	shallow, err := graph.Callers("fixmod/b.Scale", 1)
	if err != nil {
		t.Fatalf("shallow callers: %v", err)
	}
	if slices.Contains(names(shallow), "TestRun") {
		t.Fatalf("depth 1 callers of Scale = %v, want no TestRun", names(shallow))
	}
	if _, err := graph.Definition("missingSymbol"); err == nil {
		t.Fatal("missing symbol resolved")
	}
}

func TestQualifiedLookup(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)

	if !graph.HasQualifier("a") || !graph.HasQualifier("b") {
		t.Fatalf("repo packages are missing as qualifiers")
	}
	if graph.HasQualifier("testing") {
		t.Fatal("testing is not a repo package")
	}
	if graph.HasQualifier("missing") {
		t.Fatal("unknown qualifier matched")
	}
	if !graph.HasQualified("a", "Run") || !graph.HasQualified("b", "Scale") {
		t.Fatal("package-qualified decls did not match")
	}
	if graph.HasQualified("a", "Missing") {
		t.Fatal("unknown name matched a package")
	}
	if !graph.HasQualified("a", "TestRun") {
		t.Fatal("test decl in the package did not match")
	}
	if !graph.HasQualified("a", "TestExternal") {
		t.Fatal("external test package decl did not match")
	}
	if !graph.HasQualifier("Alpha") || !graph.HasQualified("Alpha", "Apply") {
		t.Fatal("type method did not match")
	}
	if graph.HasQualified("Alpha", "Missing") {
		t.Fatal("unknown method matched a type")
	}
}

func TestQualifiedValuesAndMembers(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)

	if !graph.HasQualified("a", "Limit") {
		t.Fatal("package-level const did not match")
	}
	if !graph.HasQualified("a", "ErrX") {
		t.Fatal("package-level var did not match")
	}
	if !graph.HasQualified("Alpha", "Count") {
		t.Fatal("struct field did not match")
	}
	if !graph.HasQualified("I", "Apply") {
		t.Fatal("interface method did not match")
	}
	if graph.HasQualified("a", "Count") {
		t.Fatal("struct field matched a package")
	}
	if graph.HasQualified("Alpha", "Limit") {
		t.Fatal("const matched a type")
	}
	if got := len(graph.Symbols("Limit", 10)); got != 0 {
		t.Fatalf("const symbols = %d, want none", got)
	}
	if got := len(graph.Symbols("Count", 10)); got != 0 {
		t.Fatalf("field symbols = %d, want none", got)
	}
}

func TestSymbolsAndFormat(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)

	if got := len(graph.Decls); got != 13 {
		t.Fatalf("decls = %d, want 13", got)
	}
	decls := graph.Symbols("apply", 10)
	if len(decls) != 2 {
		t.Fatalf("apply symbols = %v", FormatDecls(decls))
	}
	for _, decl := range decls {
		if !strings.Contains(FormatDecl(decl), decl.File+":") {
			t.Fatalf("formatted decl = %q", FormatDecl(decl))
		}
	}
	if got := FormatDecls(nil); !strings.Contains(got, "No declarations") {
		t.Fatalf("empty format = %q", got)
	}
	if summary := FormatSummary(graph); !strings.Contains(summary, "precise=false") {
		t.Fatalf("summary = %q", summary)
	}
}

func TestPreciseUpgradesMethodEdges(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	graph, err := BuildCodeGraph(context.Background(), "testdata/fixmod", CodeGraphOptions{Precise: true})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !graph.Precise {
		t.Skip("type checking is unavailable in this environment")
	}
	if label := edgeLabel(graph, "fixmod/a.UsePaths", "fixmod/a.Alpha.Apply"); label != EdgeExact {
		t.Fatalf("UsePaths->Alpha.Apply label = %q, want exact", label)
	}
	if label := edgeLabel(graph, "fixmod/a.UsePaths", "fixmod/a.Beta.Apply"); label != EdgeExact {
		t.Fatalf("UsePaths->Beta.Apply label = %q, want exact", label)
	}
}
