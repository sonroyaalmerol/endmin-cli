package codegraph

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func polyglotGraph(t *testing.T) *Graph {
	t.Helper()
	graph, err := Build(context.Background(), "testdata/polyglot", Options{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return graph
}

func declIn(t *testing.T, graph *Graph, file, name string) Decl {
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
	if greeter.Kind != KindType || greeter.Line != 1 || greeter.EndLine <= greeter.Line {
		t.Fatalf("Greeter = %+v", greeter)
	}
	greet := declIn(t, graph, "pkg/app.py", "greet")
	if greet.Kind != KindMethod || greet.Recv != "Greeter" || greet.Line != 2 || greet.EndLine <= greet.Line {
		t.Fatalf("greet = %+v", greet)
	}
	helper := declIn(t, graph, "pkg/app.py", "helper")
	if helper.Kind != KindFunc || helper.Recv != "" || helper.EndLine <= helper.Line {
		t.Fatalf("helper = %+v", helper)
	}
	formatName := declIn(t, graph, "pkg/util.py", "format_name")
	if formatName.Kind != KindFunc {
		t.Fatalf("format_name = %+v", formatName)
	}

	store := declIn(t, graph, "web/main.ts", "Store")
	if store.Kind != KindType || store.EndLine <= store.Line {
		t.Fatalf("Store = %+v", store)
	}
	load := declIn(t, graph, "web/main.ts", "load")
	if load.Kind != KindMethod || load.Recv != "Store" || load.EndLine <= load.Line {
		t.Fatalf("load = %+v", load)
	}
	run := declIn(t, graph, "web/main.ts", "run")
	if run.Kind != KindFunc || run.EndLine <= run.Line+2 {
		t.Fatalf("run = %+v", run)
	}
	fetchItems := declIn(t, graph, "web/api.js", "fetchItems")
	if fetchItems.Kind != KindFunc || fetchItems.EndLine <= fetchItems.Line {
		t.Fatalf("fetchItems = %+v", fetchItems)
	}

	engine := declIn(t, graph, "lib/lib.rs", "Engine")
	if engine.Kind != KindType || engine.EndLine <= engine.Line {
		t.Fatalf("Engine = %+v", engine)
	}
	start := declIn(t, graph, "lib/lib.rs", "start")
	if start.Kind != KindMethod || start.Recv != "Engine" || start.EndLine <= start.Line {
		t.Fatalf("start = %+v", start)
	}
	main := declIn(t, graph, "lib/lib.rs", "main")
	if main.Kind != KindFunc || main.EndLine <= main.Line {
		t.Fatalf("main = %+v", main)
	}
	if other := declIn(t, graph, "lib/other.rs", "run_engine"); other.Kind != KindFunc {
		t.Fatalf("run_engine = %+v", other)
	}

	build := declIn(t, graph, "scripts/build.sh", "build")
	if build.Kind != KindFunc || build.EndLine <= build.Line {
		t.Fatalf("build = %+v", build)
	}

	javaMain := declIn(t, graph, "Main.java", "Main")
	if javaMain.Kind != KindType || javaMain.PkgName != "demo.app" {
		t.Fatalf("Main = %+v", javaMain)
	}
	javaRun := declIn(t, graph, "Main.java", "run")
	if javaRun.Kind != KindMethod || javaRun.Recv != "Main" || javaRun.PkgName != "demo.app" {
		t.Fatalf("run = %+v", javaRun)
	}

	compute := declIn(t, graph, "c/x.c", "compute")
	if compute.Kind != KindFunc || compute.EndLine <= compute.Line {
		t.Fatalf("compute = %+v", compute)
	}
	if point := declIn(t, graph, "c/x.c", "point"); point.Kind != KindType {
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

func TestTreeSitterRegexFallback(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	page := declIn(t, graph, "ui/page.templ", "Page")
	if page.Kind != KindFunc || page.Line != 1 {
		t.Fatalf("Page = %+v", page)
	}
	if page.ID != "ui/page.templ:1" {
		t.Fatalf("Page ID = %q", page.ID)
	}
}

func TestTreeSitterSyntaxErrorRecovery(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	if decl := declIn(t, graph, "broken/bad.py", "ok"); decl.Kind != KindFunc || decl.Line != 1 {
		t.Fatalf("ok = %+v", decl)
	}
}

func TestTreeSitterRefs(t *testing.T) {
	t.Parallel()
	files := indexGeneric(context.Background(), "testdata/polyglot", nil)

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
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/polyglot")); err != nil {
		t.Fatalf("copy: %v", err)
	}
	ctx := context.Background()
	before := parseCount.Load()
	first := indexGeneric(ctx, dir, nil)
	parsed := parseCount.Load() - before
	if parsed != int64(len(first)) {
		t.Fatalf("parsed = %d, files = %d", parsed, len(first))
	}
	before = parseCount.Load()
	second := indexGeneric(ctx, dir, first)
	if grew := parseCount.Load() - before; grew != 0 {
		t.Fatalf("re-parse count = %d, want 0", grew)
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
	before = parseCount.Load()
	third := indexGeneric(ctx, dir, second)
	if grew := parseCount.Load() - before; grew != 1 {
		t.Fatalf("re-parse count after edit = %d, want 1", grew)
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
