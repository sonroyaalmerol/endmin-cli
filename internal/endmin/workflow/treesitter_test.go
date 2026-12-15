package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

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
