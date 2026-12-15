package workflow

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

func TestFileDeclsSortedByName(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)
	decls := graph.FileDecls("./a/a.go")
	if len(decls) == 0 {
		t.Fatal("a/a.go has no declarations")
	}
	for i := 1; i < len(decls); i++ {
		prev, cur := decls[i-1], decls[i]
		if cur.Line < prev.Line || (cur.Line == prev.Line && cur.ID < prev.ID) {
			t.Fatalf("declarations are not sorted at %d: %+v then %+v", i, prev, cur)
		}
	}
	names := make([]string, 0, len(decls))
	for _, decl := range decls {
		names = append(names, decl.Name)
	}
	for _, want := range []string{"I", "Alpha", "Apply", "Beta", "Run", "helper", "UsePaths"} {
		if !slices.Contains(names, want) {
			t.Fatalf("a/a.go names = %v, want %q", names, want)
		}
	}
	if got := graph.FileDecls("a/missing.go"); len(got) != 0 {
		t.Fatalf("missing file decls = %+v", got)
	}
}

func TestOutlineFilesPrefix(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)
	files := graph.OutlineFiles("a")
	want := []string{"a/a.go", "a/a_test.go", "a/ext_test.go"}
	if !slices.Equal(files, want) {
		t.Fatalf("OutlineFiles(a) = %v, want %v", files, want)
	}
	if all := graph.OutlineFiles("."); !slices.Equal(all, append(slices.Clone(want), "b/b.go")) {
		t.Fatalf("OutlineFiles(.) = %v", all)
	}
	if single := graph.OutlineFiles("a/a.go"); !slices.Equal(single, []string{"a/a.go"}) {
		t.Fatalf("OutlineFiles(a/a.go) = %v", single)
	}
	if none := graph.OutlineFiles("zzz"); len(none) != 0 {
		t.Fatalf("OutlineFiles(zzz) = %v", none)
	}
}

func TestFormatOutline(t *testing.T) {
	t.Parallel()
	groups := []OutlineGroup{
		{File: "a/a.go", Decls: []Decl{
			{Name: "Run", Kind: DeclFunc, Line: 12, EndLine: 14},
			{Name: "Apply", Recv: "Alpha", Kind: DeclMethod, Line: 8, EndLine: 8},
		}},
	}
	text := FormatOutline(groups, 2, 5)
	lines := strings.Split(text, "\n")
	if lines[0] != "a/a.go" {
		t.Fatalf("outline header = %q", lines[0])
	}
	if lines[1] != "  L12-14 func Run" {
		t.Fatalf("outline line = %q", lines[1])
	}
	if lines[2] != "  L8-8 method Alpha.Apply" {
		t.Fatalf("outline line = %q", lines[2])
	}
	if !strings.HasSuffix(text, "[2 of 5 symbols shown]") {
		t.Fatalf("outline footer = %q", text)
	}
	if empty := FormatOutline(nil, 0, 0); empty != "[0 of 0 symbols shown]" {
		t.Fatalf("empty outline = %q", empty)
	}
}

func polyglotGraph(t *testing.T) *CodeGraph {
	t.Helper()
	graph, err := BuildCodeGraph(context.Background(), "testdata/polyglot", CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return graph
}

func declIn(t *testing.T, graph *CodeGraph, file, name string) Decl {
	t.Helper()
	for _, decl := range graph.Decls {
		if decl.File == file && decl.Name == name {
			return decl
		}
	}
	t.Fatalf("decl %s in %s is missing", name, file)
	return Decl{}
}

func TestTreeSitterDecls(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	greeter := declIn(t, graph, "pkg/app.py", "Greeter")
	if greeter.Kind != DeclType || greeter.Line != 1 || greeter.EndLine <= greeter.Line {
		t.Fatalf("Greeter = %+v", greeter)
	}
	greet := declIn(t, graph, "pkg/app.py", "greet")
	if greet.Kind != DeclMethod || greet.Recv != "Greeter" || greet.Line != 2 || greet.EndLine <= greet.Line {
		t.Fatalf("greet = %+v", greet)
	}
	helper := declIn(t, graph, "pkg/app.py", "helper")
	if helper.Kind != DeclFunc || helper.Recv != "" || helper.EndLine <= helper.Line {
		t.Fatalf("helper = %+v", helper)
	}
	formatName := declIn(t, graph, "pkg/util.py", "format_name")
	if formatName.Kind != DeclFunc {
		t.Fatalf("format_name = %+v", formatName)
	}

	store := declIn(t, graph, "web/main.ts", "Store")
	if store.Kind != DeclType || store.EndLine <= store.Line {
		t.Fatalf("Store = %+v", store)
	}
	load := declIn(t, graph, "web/main.ts", "load")
	if load.Kind != DeclMethod || load.Recv != "Store" || load.EndLine <= load.Line {
		t.Fatalf("load = %+v", load)
	}
	run := declIn(t, graph, "web/main.ts", "run")
	if run.Kind != DeclFunc || run.EndLine <= run.Line+2 {
		t.Fatalf("run = %+v", run)
	}
	fetchItems := declIn(t, graph, "web/api.js", "fetchItems")
	if fetchItems.Kind != DeclFunc || fetchItems.EndLine <= fetchItems.Line {
		t.Fatalf("fetchItems = %+v", fetchItems)
	}

	engine := declIn(t, graph, "lib/lib.rs", "Engine")
	if engine.Kind != DeclType || engine.EndLine <= engine.Line {
		t.Fatalf("Engine = %+v", engine)
	}
	start := declIn(t, graph, "lib/lib.rs", "start")
	if start.Kind != DeclMethod || start.Recv != "Engine" || start.EndLine <= start.Line {
		t.Fatalf("start = %+v", start)
	}
	main := declIn(t, graph, "lib/lib.rs", "main")
	if main.Kind != DeclFunc || main.EndLine <= main.Line {
		t.Fatalf("main = %+v", main)
	}
	if other := declIn(t, graph, "lib/other.rs", "run_engine"); other.Kind != DeclFunc {
		t.Fatalf("run_engine = %+v", other)
	}

	build := declIn(t, graph, "scripts/build.sh", "build")
	if build.Kind != DeclFunc || build.EndLine <= build.Line {
		t.Fatalf("build = %+v", build)
	}

	javaMain := declIn(t, graph, "Main.java", "Main")
	if javaMain.Kind != DeclType || javaMain.PkgName != "demo.app" {
		t.Fatalf("Main = %+v", javaMain)
	}
	javaRun := declIn(t, graph, "Main.java", "run")
	if javaRun.Kind != DeclMethod || javaRun.Recv != "Main" || javaRun.PkgName != "demo.app" {
		t.Fatalf("run = %+v", javaRun)
	}

	compute := declIn(t, graph, "c/x.c", "compute")
	if compute.Kind != DeclFunc || compute.EndLine <= compute.Line {
		t.Fatalf("compute = %+v", compute)
	}
	if point := declIn(t, graph, "c/x.c", "point"); point.Kind != DeclType {
		t.Fatalf("point = %+v", point)
	}
}

func TestTreeSitterTestFlags(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	if decl := declIn(t, graph, "pkg/app.py", "test_helper"); !decl.Test {
		t.Fatalf("test_helper = %+v", decl)
	}
	if decl := declIn(t, graph, "pkg/app.py", "helper"); decl.Test {
		t.Fatalf("helper = %+v", decl)
	}
	if decl := declIn(t, graph, "web/run.test.ts", "loadsStore"); !decl.Test {
		t.Fatalf("loadsStore = %+v", decl)
	}
	if decl := declIn(t, graph, "web/main.ts", "run"); decl.Test {
		t.Fatalf("run = %+v", decl)
	}
}

func TestTreeSitterNestedFunctions(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	greet := declIn(t, graph, "pkg/app.py", "greet")
	inner := declIn(t, graph, "pkg/app.py", "inner")
	if inner.Kind != DeclFunc || inner.Recv != "" {
		t.Fatalf("inner = %+v", inner)
	}
	if inner.Line <= greet.Line || inner.EndLine >= greet.EndLine {
		t.Fatalf("inner = %+v, greet = %+v", inner, greet)
	}
}

func TestTreeSitterNamespaces(t *testing.T) {
	t.Parallel()
	graph, err := BuildCodeGraph(context.Background(), "testdata/langs/cs_ns", CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	cases := []struct {
		file string
		name string
		pkg  string
	}{
		{"two.cs", "X", "A"},
		{"two.cs", "Y", "B"},
		{"two.cs", "Z", "Outer.Inner"},
		{"file.cs", "W", "C"},
	}
	for _, tc := range cases {
		decl := declIn(t, graph, tc.file, tc.name)
		if decl.PkgName != tc.pkg {
			t.Fatalf("%s in %s PkgName = %q, want %q", tc.name, tc.file, decl.PkgName, tc.pkg)
		}
	}
}

func TestTreeSitterSameLineDecls(t *testing.T) {
	t.Parallel()
	lang, ok := languageFor("f.ts")
	if !ok {
		t.Fatal("typescript is not bound")
	}
	src := []byte("const a = () => 1; const b = () => 2\n")
	result, err := parseSource(context.Background(), lang, "f.ts", src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(result.decls) != 2 {
		t.Fatalf("decls = %+v, want 2", result.decls)
	}
	decls := declsFromTS("f.ts", "typescript", result.decls)
	if decls[0].Name != "a" || decls[1].Name != "b" {
		t.Fatalf("decls = %+v", decls)
	}
	if decls[0].ID != "f.ts:1" {
		t.Fatalf("first ID = %q", decls[0].ID)
	}
	want := fmt.Sprintf("f.ts:1:%d", result.decls[1].startCol)
	if decls[1].ID != want {
		t.Fatalf("second ID = %q, want %q", decls[1].ID, want)
	}
	if result.decls[1].startCol <= result.decls[0].startCol {
		t.Fatalf("columns = %d, %d", result.decls[0].startCol, result.decls[1].startCol)
	}
}

func TestTreeSitterHeuristicEdges(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	formatName := declIn(t, graph, "pkg/util.py", "format_name")
	helper := declIn(t, graph, "pkg/app.py", "helper")
	if label := edgeLabel(graph, helper.ID, formatName.ID); label != EdgeHeuristic {
		t.Fatalf("helper->format_name label = %q, want heuristic", label)
	}
	callees, err := graph.Callees(helper.ID, 1)
	if err != nil {
		t.Fatalf("callees: %v", err)
	}
	if !slices.Contains(names(callees), "format_name") {
		t.Fatalf("callees of helper = %v", names(callees))
	}
	callers, err := graph.Callers(formatName.ID, 1)
	if err != nil {
		t.Fatalf("callers: %v", err)
	}
	if !slices.Contains(names(callers), "helper") {
		t.Fatalf("callers of format_name = %v", names(callers))
	}

	fetchItems := declIn(t, graph, "web/api.js", "fetchItems")
	load := declIn(t, graph, "web/main.ts", "load")
	if label := edgeLabel(graph, load.ID, fetchItems.ID); label != EdgeHeuristic {
		t.Fatalf("load->fetchItems label = %q, want heuristic", label)
	}
	runEngine := declIn(t, graph, "lib/other.rs", "run_engine")
	main := declIn(t, graph, "lib/lib.rs", "main")
	if label := edgeLabel(graph, main.ID, runEngine.ID); label != EdgeHeuristic {
		t.Fatalf("main->run_engine label = %q, want heuristic", label)
	}

	compute := declIn(t, graph, "c/x.c", "compute")
	cHelper := declIn(t, graph, "c/x.c", "helper")
	if label := edgeLabel(graph, compute.ID, cHelper.ID); label != EdgeHeuristic {
		t.Fatalf("compute->helper label = %q, want heuristic", label)
	}
}

func declByRecv(t *testing.T, graph *CodeGraph, file, recv, name string) Decl {
	t.Helper()
	for _, decl := range graph.Decls {
		if decl.File == file && decl.Recv == recv && decl.Name == name {
			return decl
		}
	}
	t.Fatalf("decl %s.%s in %s is missing", recv, name, file)
	return Decl{}
}

func TestTreeSitterReceiverResolution(t *testing.T) {
	t.Parallel()
	graph, err := BuildCodeGraph(context.Background(), "testdata/langs", CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	aRun := declIn(t, graph, "py/shapes.py", "run")
	aM := declByRecv(t, graph, "py/shapes.py", "A", "m")
	bM := declByRecv(t, graph, "py/shapes.py", "B", "m")
	if label := edgeLabel(graph, aRun.ID, aM.ID); label != EdgeHeuristic {
		t.Fatalf("A.run->A.m label = %q, want heuristic", label)
	}
	if label := edgeLabel(graph, aRun.ID, bM.ID); label != "" {
		t.Fatalf("A.run->B.m label = %q, want none", label)
	}

	runAll := declIn(t, graph, "py/app.py", "run_all")
	helperBuild := declByRecv(t, graph, "py/app.py", "Helper", "build")
	if label := edgeLabel(graph, runAll.ID, helperBuild.ID); label != EdgeHeuristic {
		t.Fatalf("run_all->Helper.build label = %q, want heuristic", label)
	}

	pyHelper := declIn(t, graph, "py/app.py", "helper")
	utilFormat := declByRecv(t, graph, "py/util.py", "", "format_name")
	util2Format := declByRecv(t, graph, "py/other/util2.py", "", "format_name")
	if label := edgeLabel(graph, pyHelper.ID, utilFormat.ID); label != EdgeHeuristic {
		t.Fatalf("helper->util.format_name label = %q, want heuristic", label)
	}
	if label := edgeLabel(graph, pyHelper.ID, util2Format.ID); label != "" {
		t.Fatalf("helper->util2.format_name label = %q, want none", label)
	}

	callM := declIn(t, graph, "py/shapes.py", "call_m")
	freeM := declByRecv(t, graph, "py/shapes.py", "", "m")
	if label := edgeLabel(graph, callM.ID, freeM.ID); label != EdgeHeuristic {
		t.Fatalf("call_m->m label = %q, want heuristic", label)
	}
	if label := edgeLabel(graph, callM.ID, aM.ID); label != "" {
		t.Fatalf("call_m->A.m label = %q, want none", label)
	}
	if label := edgeLabel(graph, callM.ID, bM.ID); label != "" {
		t.Fatalf("call_m->B.m label = %q, want none", label)
	}
}

func TestTreeSitterLangEdges(t *testing.T) {
	t.Parallel()
	graph, err := BuildCodeGraph(context.Background(), "testdata/langs", CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	cases := []struct {
		lang   string
		file   string
		from   string
		toRecv string
		to     string
	}{
		{"kotlin", "kt/A.kt", "build", "Factory", "create"},
		{"cpp", "cpp/a.cpp", "render", "Widget", "paint"},
		{"ruby", "rb/a.rb", "build", "Util", "format_name"},
		{"php", "php/A.php", "build", "Widget", "create"},
		{"c_sharp", "cs/A.cs", "Render", "Widget", "Paint"},
		{"tsx", "tsx/a.tsx", "build", "Panel", "create"},
	}
	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			from := declIn(t, graph, tc.file, tc.from)
			to := declByRecv(t, graph, tc.file, tc.toRecv, tc.to)
			if label := edgeLabel(graph, from.ID, to.ID); label != EdgeHeuristic {
				t.Fatalf("%s->%s.%s label = %q, want heuristic", tc.from, tc.toRecv, tc.to, label)
			}
		})
	}
}

func TestTreeSitterQualifiedResolve(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	greet, err := graph.Definition("Greeter.greet")
	if err != nil {
		t.Fatalf("Greeter.greet: %v", err)
	}
	if greet.File != "pkg/app.py" || greet.Recv != "Greeter" || greet.Name != "greet" {
		t.Fatalf("Greeter.greet = %+v", greet)
	}
	run, err := graph.Definition("demo.app.Main.run")
	if err != nil {
		t.Fatalf("demo.app.Main.run: %v", err)
	}
	if run.File != "Main.java" || run.Recv != "Main" || run.Name != "run" {
		t.Fatalf("demo.app.Main.run = %+v", run)
	}
	if qualified, err := graph.Definition("demo.app.Main::run"); err != nil || qualified.ID != run.ID {
		t.Fatalf("demo.app.Main::run = %+v, %v", qualified, err)
	}
}

func TestTreeSitterCrossFamily(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	caller := declIn(t, graph, "py_cross/caller.py", "call_js")
	fetchItems := declIn(t, graph, "web/api.js", "fetchItems")
	if label := edgeLabel(graph, caller.ID, fetchItems.ID); label != "" {
		t.Fatalf("call_js->fetchItems label = %q, want no edge", label)
	}
}

func TestTreeSitterDiffImpact(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	greet := declIn(t, graph, "pkg/app.py", "greet")
	line := greet.Line + 2
	diff := fmt.Sprintf("+++ b/pkg/app.py\n@@ -%d,1 +%d,1 @@\n-old\n+new\n", line, line)
	result := graph.DiffImpact(diff)
	if !slices.Contains(names(result.Decls), "greet") {
		t.Fatalf("impact decls = %v", names(result.Decls))
	}
}

func TestTreeSitterGoIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":    "module isolation\n\ngo 1.27\n",
		"a/a.go":    "package a\n\ntype Runner struct{}\n\nfunc (r Runner) Run() {}\n\nfunc Call(r Runner) {\n\tr.Run()\n}\n",
		"a/a.py":    "class A:\n    def Run(self):\n        return 1\n",
		"a/util.go": "package a\n",
	}
	for rel, content := range files {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	graph, err := BuildCodeGraph(context.Background(), dir, CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	call := declIn(t, graph, "a/a.go", "Call")
	pythonRun := declIn(t, graph, "a/a.py", "Run")
	if label := edgeLabel(graph, call.ID, pythonRun.ID); label != "" {
		t.Fatalf("Call->Run label = %q, want no edge", label)
	}
}

func TestTreeSitterRegexFallback(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	page := declIn(t, graph, "ui/page.templ", "Page")
	if page.Kind != DeclFunc || page.Line != 1 {
		t.Fatalf("Page = %+v", page)
	}
	if page.ID != "ui/page.templ:1" {
		t.Fatalf("Page ID = %q", page.ID)
	}
}

func TestTreeSitterSyntaxErrorRecovery(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	if decl := declIn(t, graph, "broken/bad.py", "ok"); decl.Kind != DeclFunc || decl.Line != 1 {
		t.Fatalf("ok = %+v", decl)
	}
}

func TestTreeSitterRefs(t *testing.T) {
	t.Parallel()
	files, _ := indexGeneric(context.Background(), "testdata/polyglot", nil)

	app := files["pkg/app.py"]
	if app.lang != "python" {
		t.Fatalf("app lang = %q", app.lang)
	}
	if !hasRef(app.refs, "format_name") {
		t.Fatalf("app refs = %+v", app.refs)
	}
	load := files["web/main.ts"]
	if load.lang != "typescript" {
		t.Fatalf("main.ts lang = %q", load.lang)
	}
	if !hasRef(load.refs, "fetchItems") {
		t.Fatalf("main.ts refs = %+v", load.refs)
	}
	if !hasRef(files["lib/lib.rs"].refs, "run_engine") {
		t.Fatalf("lib.rs refs = %+v", files["lib/lib.rs"].refs)
	}
	if files["ui/page.templ"].lang != "" {
		t.Fatalf("templ lang = %q", files["ui/page.templ"].lang)
	}
}

func hasRef(refs []tsRef, name string) bool {
	for _, ref := range refs {
		if ref.name == name && ref.line > 0 {
			return true
		}
	}
	return false
}

func TestTreeSitterCache(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/polyglot")); err != nil {
		t.Fatalf("copy: %v", err)
	}
	ctx := context.Background()
	first, parsed := indexGeneric(ctx, dir, nil)
	if parsed == 0 {
		t.Fatal("first parse count = 0")
	}
	if parsed != len(first) {
		t.Fatalf("parsed = %d, files = %d", parsed, len(first))
	}
	second, reparsed := indexGeneric(ctx, dir, first)
	if reparsed != 0 {
		t.Fatalf("re-parse count = %d, want 0", reparsed)
	}
	if len(second) != len(first) {
		t.Fatalf("second = %d files, first = %d files", len(second), len(first))
	}

	touched := filepath.Join(dir, "pkg", "util.py")
	data, err := os.ReadFile(touched)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	data = append(data, []byte("\ndef extra():\n    return 1\n")...)
	if err := os.WriteFile(touched, data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	mtime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(touched, mtime, mtime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	third, reparsed := indexGeneric(ctx, dir, second)
	if reparsed != 1 {
		t.Fatalf("re-parse count after edit = %d, want 1", reparsed)
	}
	if !hasRef(third["pkg/app.py"].refs, "format_name") {
		t.Fatalf("edited file refs = %+v", third["pkg/app.py"].refs)
	}
	found := false
	for _, decl := range third["pkg/util.py"].decls {
		if decl.Name == "extra" {
			found = true
		}
	}
	if !found {
		t.Fatalf("extra is missing from the edited file")
	}
}

func TestTreeSitterFallback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "top.py"), []byte("print(foo())\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	files, parsed := indexGeneric(context.Background(), dir, nil)
	if parsed != 1 {
		t.Fatalf("parsed = %d, want 1", parsed)
	}
	top := files["top.py"]
	if len(top.decls) != 0 {
		t.Fatalf("decls = %+v, want none", top.decls)
	}
	if !hasRef(top.refs, "foo") {
		t.Fatalf("refs = %+v", top.refs)
	}
	page := indexRegexFile("ui/page.templ", []byte("templ Page() {\n}\n"))
	if len(page) != 1 || page[0].Name != "Page" {
		t.Fatalf("regex decls = %+v", page)
	}
}

func TestTreeSitterTestDetection(t *testing.T) {
	t.Parallel()
	graph, err := BuildCodeGraph(context.Background(), "testdata/langs", CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	cases := []struct {
		file string
		name string
		test bool
	}{
		{"java/A.java", "checksRun", true},
		{"java/A.java", "run", false},
		{"cs/A.cs", "ChecksRender", true},
		{"cs/A.cs", "Render", false},
		{"kt/A.kt", "checksRender", true},
		{"kt/A.kt", "render", false},
		{"rs/a.rs", "checks_run", true},
		{"rs/a.rs", "helper", false},
		{"rb/a_spec.rb", "renders", true},
		{"rb/a.rb", "build", false},
		{"py/app.py", "testx", true},
		{"py/app.py", "helper", false},
		{"php/ATest.php", "testFoo", true},
		{"php/A.php", "build", false},
	}
	for _, tc := range cases {
		decl := declIn(t, graph, tc.file, tc.name)
		if decl.Test != tc.test {
			t.Fatalf("%s in %s Test = %t, want %t", tc.name, tc.file, decl.Test, tc.test)
		}
	}
	if !isTestDecl("php/a.php", "render", "php", true) {
		t.Fatal("php marker was not detected")
	}
	if isTestDecl("php/a.php", "render", "php", false) {
		t.Fatal("php helper was marked as a test")
	}
}

func TestIndexedExtensions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := map[string]string{
		"a.md":    "# Notes\n\n```\ndef foo():\n    return 1\n```\n",
		"a.css":   "body { color: red; }\n",
		"a.html":  "<html><body></body></html>\n",
		"a.sql":   "create table t (id integer);\n",
		"a.proto": "message Foo {\n  rpc Bar(Request) returns (Response);\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	result, parsed := indexGeneric(context.Background(), dir, nil)
	if parsed != 1 {
		t.Fatalf("parsed = %d, want 1", parsed)
	}
	for _, name := range []string{"a.md", "a.css", "a.html", "a.sql"} {
		if _, ok := result[name]; ok {
			t.Fatalf("%s was indexed", name)
		}
	}
	kinds := map[string]string{}
	for _, decl := range result["a.proto"].decls {
		kinds[decl.Name] = decl.Kind
	}
	if kinds["Foo"] != DeclType || kinds["Bar"] != DeclFunc {
		t.Fatalf("proto decls = %+v", kinds)
	}
	if !graphInput("a.go") || !graphInput("go.mod") || !graphInput("a.templ") || !graphInput("a.proto") {
		t.Fatal("graph input was rejected")
	}
	if graphInput("a.md") || graphInput("a.css") || graphInput("a.html") || graphInput("a.sql") {
		t.Fatal("non-source input was accepted")
	}
}

func TestTreeSitterQueries(t *testing.T) {
	t.Parallel()
	for _, lang := range tsLanguages {
		binding, query, err := lang.compile()
		if err != nil {
			t.Fatalf("%s: %v", lang.name, err)
		}
		if binding == nil || query == nil {
			t.Fatalf("%s: binding or query is nil", lang.name)
		}
		if lang.family == "" {
			t.Fatalf("%s: family is empty", lang.name)
		}
	}
	if len(tsExtensions) == 0 {
		t.Fatal("no extensions are bound")
	}
}

func TestFormatDeclNamesGenericDecls(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	greet := declIn(t, graph, "pkg/app.py", "greet")
	if got, want := FormatDecl(greet), "pkg/app.py:2-6 method Greeter.greet pkg/app.py:2"; got != want {
		t.Fatalf("FormatDecl(greet) = %q, want %q", got, want)
	}
	formatName := declIn(t, graph, "pkg/util.py", "format_name")
	if got, want := FormatDecl(formatName), "pkg/util.py:1-2 func format_name pkg/util.py:1"; got != want {
		t.Fatalf("FormatDecl(format_name) = %q, want %q", got, want)
	}
	page := declIn(t, graph, "ui/page.templ", "Page")
	if got, want := FormatDecl(page), "ui/page.templ:1 func Page ui/page.templ:1"; got != want {
		t.Fatalf("FormatDecl(Page) = %q, want %q", got, want)
	}
}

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

type goldenDecl struct {
	name      string
	kind      string
	container string
	pkg       string
	line      int
}

type goldenRef struct {
	name     string
	receiver string
}

type goldenCase struct {
	file  string
	decls []goldenDecl
	refs  []goldenRef
}

var goldenCases = map[string]goldenCase{
	"python": {
		file: "py/app.py",
		decls: []goldenDecl{
			{name: "Greeter", kind: DeclType, line: 4},
			{name: "greet", kind: DeclMethod, container: "Greeter", line: 5},
			{name: "Helper", kind: DeclType, line: 9},
			{name: "build", kind: DeclMethod, container: "Helper", line: 11},
			{name: "helper", kind: DeclFunc, line: 15},
			{name: "run_all", kind: DeclFunc, line: 19},
			{name: "testx", kind: DeclFunc, line: 25},
		},
		refs: []goldenRef{
			{name: "Greeter"},
			{name: "build", receiver: "Helper"},
			{name: "format_name"},
			{name: "format_name", receiver: "util"},
			{name: "helper"},
			{name: "strip", receiver: "name"},
		},
	},
	"javascript": {
		file: "js/a.js",
		decls: []goldenDecl{
			{name: "format", kind: DeclFunc, line: 1},
			{name: "Widget", kind: DeclType, line: 5},
			{name: "create", kind: DeclMethod, container: "Widget", line: 6},
			{name: "render", kind: DeclMethod, container: "Widget", line: 10},
			{name: "paint", kind: DeclMethod, container: "Widget", line: 15},
			{name: "build", kind: DeclFunc, line: 20},
		},
		refs: []goldenRef{
			{name: "String"},
			{name: "create", receiver: "Widget"},
			{name: "format"},
			{name: "paint", receiver: "this"},
			{name: "render", receiver: "widget"},
		},
	},
	"typescript": {
		file: "ts/a.ts",
		decls: []goldenDecl{
			{name: "format", kind: DeclFunc, line: 1},
			{name: "Widget", kind: DeclType, line: 5},
			{name: "create", kind: DeclMethod, container: "Widget", line: 6},
			{name: "render", kind: DeclMethod, container: "Widget", line: 10},
			{name: "paint", kind: DeclMethod, container: "Widget", line: 15},
			{name: "build", kind: DeclFunc, line: 20},
		},
		refs: []goldenRef{
			{name: "create", receiver: "Widget"},
			{name: "format"},
			{name: "paint", receiver: "this"},
			{name: "render", receiver: "widget"},
			{name: "trim", receiver: "value"},
		},
	},
	"tsx": {
		file: "tsx/a.tsx",
		decls: []goldenDecl{
			{name: "format", kind: DeclFunc, line: 1},
			{name: "Panel", kind: DeclType, line: 5},
			{name: "create", kind: DeclMethod, container: "Panel", line: 6},
			{name: "render", kind: DeclMethod, container: "Panel", line: 10},
			{name: "paint", kind: DeclMethod, container: "Panel", line: 15},
			{name: "build", kind: DeclFunc, line: 20},
		},
		refs: []goldenRef{
			{name: "create", receiver: "Panel"},
			{name: "format"},
			{name: "paint", receiver: "this"},
			{name: "render", receiver: "panel"},
			{name: "trim", receiver: "value"},
		},
	},
	"rust": {
		file: "rs/a.rs",
		decls: []goldenDecl{
			{name: "Engine", kind: DeclType, line: 1},
			{name: "new", kind: DeclMethod, container: "Engine", line: 6},
			{name: "start", kind: DeclMethod, container: "Engine", line: 10},
			{name: "run", kind: DeclMethod, container: "Engine", line: 14},
			{name: "helper", kind: DeclFunc, line: 19},
			{name: "main", kind: DeclFunc, line: 23},
			{name: "checks_run", kind: DeclFunc, line: 31},
		},
		refs: []goldenRef{
			{name: "helper"},
			{name: "new", receiver: "Engine"},
			{name: "run", receiver: "self"},
			{name: "start", receiver: "Engine.new()"},
			{name: "start", receiver: "engine"},
		},
	},
	"bash": {
		file: "sh/a.sh",
		decls: []goldenDecl{
			{name: "build", kind: DeclFunc, line: 1},
			{name: "deploy", kind: DeclFunc, line: 5},
		},
		refs: []goldenRef{
			{name: "build"},
			{name: "deploy"},
			{name: "echo"},
		},
	},
	"java": {
		file: "java/A.java",
		decls: []goldenDecl{
			{name: "App", kind: DeclType, pkg: "demo.app", line: 5},
			{name: "create", kind: DeclMethod, container: "App", pkg: "demo.app", line: 6},
			{name: "run", kind: DeclMethod, container: "App", pkg: "demo.app", line: 10},
			{name: "helper", kind: DeclMethod, container: "App", pkg: "demo.app", line: 16},
			{name: "checksRun", kind: DeclMethod, container: "App", pkg: "demo.app", line: 19},
		},
		refs: []goldenRef{
			{name: "create", receiver: "App"},
			{name: "helper"},
			{name: "helper", receiver: "this"},
			{name: "run"},
		},
	},
	"kotlin": {
		file: "kt/A.kt",
		decls: []goldenDecl{
			{name: "Widget", kind: DeclType, pkg: "demo.kt", line: 3},
			{name: "render", kind: DeclMethod, container: "Widget", pkg: "demo.kt", line: 4},
			{name: "paint", kind: DeclMethod, container: "Widget", pkg: "demo.kt", line: 9},
			{name: "checksRender", kind: DeclMethod, container: "Widget", pkg: "demo.kt", line: 13},
			{name: "Factory", kind: DeclType, pkg: "demo.kt", line: 19},
			{name: "create", kind: DeclMethod, container: "Factory", pkg: "demo.kt", line: 20},
			{name: "format", kind: DeclFunc, pkg: "demo.kt", line: 25},
			{name: "build", kind: DeclFunc, pkg: "demo.kt", line: 29},
		},
		refs: []goldenRef{
			{name: "Widget"},
			{name: "create", receiver: "Factory"},
			{name: "format"},
			{name: "length", receiver: "value"},
			{name: "paint", receiver: "this"},
			{name: "render"},
			{name: "render", receiver: "widget"},
		},
	},
	"c": {
		file: "c/a.c",
		decls: []goldenDecl{
			{name: "point", kind: DeclType, line: 3},
			{name: "helper", kind: DeclFunc, line: 7},
			{name: "compute", kind: DeclFunc, line: 11},
		},
		refs: []goldenRef{
			{name: "helper"},
		},
	},
	"cpp": {
		file: "cpp/a.cpp",
		decls: []goldenDecl{
			{name: "Widget", kind: DeclType, line: 1},
			{name: "create", kind: DeclMethod, container: "Widget", line: 3},
			{name: "render", kind: DeclMethod, container: "Widget", line: 7},
			{name: "paint", kind: DeclMethod, container: "Widget", line: 11},
			{name: "helper", kind: DeclFunc, line: 16},
			{name: "build", kind: DeclFunc, line: 20},
		},
		refs: []goldenRef{
			{name: "Widget"},
			{name: "create", receiver: "Widget"},
			{name: "helper"},
			{name: "paint", receiver: "this"},
			{name: "render", receiver: "widget"},
		},
	},
	"ruby": {
		file: "rb/a.rb",
		decls: []goldenDecl{
			{name: "Demo", kind: DeclType, line: 1},
			{name: "Widget", kind: DeclType, line: 2},
			{name: "render", kind: DeclMethod, container: "Widget", line: 3},
			{name: "paint", kind: DeclMethod, container: "Widget", line: 7},
			{name: "Util", kind: DeclType, line: 12},
			{name: "format_name", kind: DeclMethod, container: "Util", line: 13},
			{name: "build", kind: DeclFunc, line: 19},
		},
		refs: []goldenRef{
			{name: "format_name", receiver: "Demo.Util"},
			{name: "paint"},
			{name: "strip", receiver: "value"},
		},
	},
	"php": {
		file: "php/A.php",
		decls: []goldenDecl{
			{name: "Widget", kind: DeclType, pkg: "Demo", line: 5},
			{name: "create", kind: DeclMethod, container: "Widget", pkg: "Demo", line: 7},
			{name: "render", kind: DeclMethod, container: "Widget", pkg: "Demo", line: 12},
			{name: "paint", kind: DeclMethod, container: "Widget", pkg: "Demo", line: 18},
			{name: "helper", kind: DeclFunc, pkg: "Demo", line: 24},
			{name: "build", kind: DeclFunc, pkg: "Demo", line: 29},
		},
		refs: []goldenRef{
			{name: "create", receiver: "Widget"},
			{name: "helper"},
			{name: "paint", receiver: "$this"},
			{name: "render", receiver: "$widget"},
		},
	},
	"c_sharp": {
		file: "cs/A.cs",
		decls: []goldenDecl{
			{name: "Widget", kind: DeclType, pkg: "Demo.Cs", line: 3},
			{name: "Create", kind: DeclMethod, container: "Widget", pkg: "Demo.Cs", line: 5},
			{name: "Render", kind: DeclMethod, container: "Widget", pkg: "Demo.Cs", line: 10},
			{name: "Paint", kind: DeclMethod, container: "Widget", pkg: "Demo.Cs", line: 16},
			{name: "ChecksRender", kind: DeclMethod, container: "Widget", pkg: "Demo.Cs", line: 21},
			{name: "Util", kind: DeclType, pkg: "Demo.Cs", line: 28},
			{name: "Format", kind: DeclMethod, container: "Util", pkg: "Demo.Cs", line: 30},
		},
		refs: []goldenRef{
			{name: "Format", receiver: "Util"},
			{name: "Paint", receiver: "this"},
			{name: "Render"},
		},
	},
}

func TestTreeSitterGolden(t *testing.T) {
	t.Parallel()
	for name, tc := range goldenCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lang, ok := languageFor(tc.file)
			if !ok {
				t.Fatalf("%s is not bound to a language", tc.file)
			}
			if lang.name != name {
				t.Fatalf("%s is bound to %s", tc.file, lang.name)
			}
			data, err := os.ReadFile(filepath.Join("testdata/langs", tc.file))
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			result, err := parseSource(context.Background(), lang, tc.file, data)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			gotDecls := make([]goldenDecl, 0, len(result.decls))
			for _, decl := range result.decls {
				gotDecls = append(gotDecls, goldenDecl{
					name:      decl.name,
					kind:      decl.kind,
					container: decl.container,
					pkg:       decl.pkgName,
					line:      decl.startLine,
				})
			}
			wantDecls := slices.Clone(tc.decls)
			slices.SortFunc(gotDecls, compareGoldenDecls)
			slices.SortFunc(wantDecls, compareGoldenDecls)
			if !slices.Equal(gotDecls, wantDecls) {
				t.Fatalf("decls = %+v, want %+v", gotDecls, wantDecls)
			}
			seen := map[goldenRef]bool{}
			gotRefs := make([]goldenRef, 0, len(result.refs))
			for _, ref := range result.refs {
				item := goldenRef{name: ref.name, receiver: ref.receiver}
				if seen[item] {
					continue
				}
				seen[item] = true
				gotRefs = append(gotRefs, item)
			}
			wantRefs := slices.Clone(tc.refs)
			slices.SortFunc(gotRefs, compareGoldenRefs)
			slices.SortFunc(wantRefs, compareGoldenRefs)
			if !slices.Equal(gotRefs, wantRefs) {
				t.Fatalf("refs = %+v, want %+v", gotRefs, wantRefs)
			}
		})
	}
}

func TestTreeSitterGoldenCoverage(t *testing.T) {
	t.Parallel()
	for _, lang := range tsLanguages {
		if _, ok := goldenCases[lang.name]; !ok {
			t.Fatalf("%s has no golden case", lang.name)
		}
	}
	for name := range goldenCases {
		found := false
		for _, lang := range tsLanguages {
			if lang.name == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("golden case %s has no language", name)
		}
	}
}

func compareGoldenDecls(left, right goldenDecl) int {
	if result := cmp.Compare(left.line, right.line); result != 0 {
		return result
	}
	if result := cmp.Compare(left.name, right.name); result != 0 {
		return result
	}
	if result := cmp.Compare(left.kind, right.kind); result != 0 {
		return result
	}
	if result := cmp.Compare(left.container, right.container); result != 0 {
		return result
	}
	return cmp.Compare(left.pkg, right.pkg)
}

func compareGoldenRefs(left, right goldenRef) int {
	if result := cmp.Compare(left.name, right.name); result != 0 {
		return result
	}
	return cmp.Compare(left.receiver, right.receiver)
}
