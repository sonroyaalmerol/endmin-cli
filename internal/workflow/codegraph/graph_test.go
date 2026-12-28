package codegraph

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestIndexRegexFileStripsCRLF(t *testing.T) {
	lf := "message Foo {\n  string name = 1;\n}\n"
	crlf := "message Foo {\r\n  string name = 1;\r\n}\r\n"
	want := indexRegexFile("a.proto", []byte(lf))
	if len(want) != 1 {
		t.Fatalf("decls = %+v, want one", want)
	}
	got := indexRegexFile("a.proto", []byte(crlf))
	if !slices.Equal(got, want) {
		t.Fatalf("CRLF decls = %+v, want %+v", got, want)
	}
	if len(got) != 0 && got[0].Line != want[0].Line {
		t.Fatalf("line = %d, want %d", got[0].Line, want[0].Line)
	}
}

func buildFixture(t *testing.T) *Graph {
	t.Helper()
	graph, err := Build(context.Background(), "testdata/fixmod", Options{})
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

func edgeLabel(graph *Graph, from, to string) string {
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
	graph, err := Build(context.Background(), "testdata/fixmod", Options{Precise: true})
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
	graph, err := Build(context.Background(), dir, Options{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	call := declIn(t, graph, "a/a.go", "Call")
	pythonRun := declIn(t, graph, "a/a.py", "Run")
	if label := edgeLabel(graph, call.ID, pythonRun.ID); label != "" {
		t.Fatalf("Call->Run label = %q, want no edge", label)
	}
}

func TestTreeSitterSyntaxErrorRecovery(t *testing.T) {
	t.Parallel()
	graph := polyglotGraph(t)

	if decl := declIn(t, graph, "broken/bad.py", "ok"); decl.Kind != DeclFunc || decl.Line != 1 {
		t.Fatalf("ok = %+v", decl)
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
			handle, err := lang.open()
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer handle.close()
			result, err := parseSource(context.Background(), lang, handle, tc.file, data)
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

func TestALargeImpactListsTestsByFileAndCapsTheRest(t *testing.T) {
	var result ImpactResult
	for i := range 120 {
		test := Decl{ID: fmt.Sprintf("p.TestT%d", i), Name: fmt.Sprintf("TestT%d", i), File: fmt.Sprintf("f%d_test.go", i%3), Line: i, Kind: DeclFunc, Test: true}
		result.Tests = append(result.Tests, test)
		result.Decls = append(result.Decls, test, Decl{ID: fmt.Sprintf("p.F%d", i), Name: fmt.Sprintf("F%d", i), File: "f.go", Line: i, Kind: DeclFunc})
	}
	text := FormatImpact(result)
	if got := strings.Count(text, "\ntests "); got != 3 {
		t.Fatalf("%d test lines, want one per file:\n%s", got, text)
	}
	if !strings.Contains(text, "… 80 more tests") || !strings.Contains(text, "… 100 more decls") {
		t.Fatalf("the rest is not counted:\n%s", text)
	}
	if strings.Count(text, "\ndecl ") != impactDecls {
		t.Fatalf("want %d decls listed:\n%s", impactDecls, text)
	}
}

func TestIndexGenericSkipsNestedTestdataDirectories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sources := map[string]string{
		"pkg/main.py":             "def main():\n    pass\n",
		"pkg/testdata/fixture.py": "def fixture():\n    pass\n",
	}
	for rel, source := range sources {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := indexGeneric(context.Background(), root, nil)
	if _, ok := files["pkg/main.py"]; !ok {
		t.Fatalf("pkg/main.py missing from generic index: %v", files)
	}
	if _, ok := files["pkg/testdata/fixture.py"]; ok {
		t.Fatalf("pkg/testdata/fixture.py was indexed below the root")
	}
	nestedRoot := filepath.Join(root, "pkg", "testdata")
	nested, _ := indexGeneric(context.Background(), nestedRoot, nil)
	if _, ok := nested["fixture.py"]; !ok {
		t.Fatalf("fixture.py missing when testdata is the root: %v", nested)
	}
}

func BenchmarkBuildSelf(b *testing.B) {
	if testing.Short() {
		b.Skip("the self graph walks the whole module")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		cacheMu.Lock()
		cacheLRU = nil
		cacheMu.Unlock()
		if _, err := Build(context.Background(), "../../..", Options{}); err != nil {
			b.Fatalf("build: %v", err)
		}
	}
}

func TestQualifiedGoDefinitions(t *testing.T) {
	graph, err := Build(t.Context(), "testdata/qualified", Options{})
	if err != nil {
		t.Fatal(err)
	}
	for symbol, want := range map[string]string{
		"scratch.Dir.Map":         "base/dir.go",
		"Dir.Map":                 "base/dir.go",
		"dir.go:Dir.Map":          "base/dir.go",
		"./base/dir.go:Dir.Map":   "base/dir.go",
		"scratch.Tagged":          "base/tagged.go",
		"prompt.Tools":            "onlytag/prompt.go",
		"onlytag/prompt.go:Tools": "onlytag/prompt.go",
	} {
		got, err := graph.Definition(symbol)
		if err != nil || got.File != want {
			t.Errorf("%s = %+v, %v, want %s", symbol, got, err, want)
		}
	}
	for _, symbol := range []string{"other.Dir.Map", "tagged.go:Dir.Map", "other/dir.go:Dir.Map", "base/dir.go:Tagged"} {
		if _, err := graph.Definition(symbol); err == nil {
			t.Errorf("%s resolved in wrong package or file", symbol)
		}
	}
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func declIDs(t *testing.T, root string) []string {
	t.Helper()
	graph, err := Build(t.Context(), root, Options{})
	if err != nil {
		t.Fatalf("build %s: %v", root, err)
	}
	ids := make([]string, 0, len(graph.Decls))
	for _, decl := range graph.Decls {
		ids = append(ids, decl.ID)
	}
	slices.Sort(ids)
	return ids
}

func TestBuildNamesPackagesAfterTheDeepestModuleWithoutAGoBinary(t *testing.T) {
	t.Setenv("PATH", "")
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":         "module example.com/app\n",
		"pkg/b.go":       "package pkg\nfunc Inner() {}\n",
		"tools/go.mod":   "module example.org/tools\n",
		"tools/t.go":     "package tools\nfunc Tool() {}\n",
		"tools/gen/g.go": "package gen\nfunc Gen() {}\n",
	})
	want := []string{"example.com/app/pkg.Inner", "example.org/tools.Tool", "example.org/tools/gen.Gen"}
	if got := declIDs(t, root); !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v from the nearest go.mod of each package", got, want)
	}
}

func TestBuildSkipsAGoModWithoutAModulePath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":     "module example.com/app\n",
		"sub/go.mod": "go 1.22\n",
		"sub/s.go":   "package sub\nfunc Sub() {}\n",
	})
	want := []string{"example.com/app/sub.Sub"}
	if got := declIDs(t, root); !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v because sub/go.mod names no module", got, want)
	}
}

func TestBuildNamesASubdirectoryAfterTheModuleAboveIt(t *testing.T) {
	t.Parallel()
	module := t.TempDir()
	writeTree(t, module, map[string]string{
		"go.mod":             "module example.com/app\n",
		"sub/tree/a.go":      "package tree\nfunc Top() {}\n",
		"sub/tree/deep/b.go": "package deep\nfunc Inner() {}\n",
	})
	want := []string{"example.com/app/sub/tree.Top", "example.com/app/sub/tree/deep.Inner"}
	if got := declIDs(t, filepath.Join(module, "sub", "tree")); !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v from the go.mod above the root", got, want)
	}
}

func TestBuildNamesPackagesByDirectoryWithoutAModule(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"a.go":     "package app\nfunc Top() {}\n",
		"pkg/b.go": "package pkg\nfunc Inner() {}\n",
	})
	want := []string{filepath.Base(root) + ".Top", "pkg.Inner"}
	slices.Sort(want)
	if got := declIDs(t, root); !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v from directory names", got, want)
	}
}

func TestBuildStopsWhenItsContextIsCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Build(ctx, t.TempDir(), Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled from the package walk", err)
	}
}

func TestPathFollowsCallsToADistantSymbol(t *testing.T) {
	t.Parallel()
	graph := buildFixture(t)
	steps, err := graph.Path("fixmod/a.TestRun", "fixmod/b.Scale")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(steps))
	for i, step := range steps {
		got[i] = step.Edge + ":" + step.Decl.Name
	}
	if want := []string{":TestRun", "exact:Run", "exact:Scale"}; !slices.Equal(got, want) {
		t.Fatalf("path = %v, want %v", got, want)
	}
	if back, err := graph.Path("fixmod/b.Scale", "fixmod/a.TestRun"); err != nil || back != nil {
		t.Fatalf("reverse path = %v (%v), want none", back, err)
	}
	if _, err := graph.Path("fixmod/a.Run", "missingSymbol"); !errors.Is(err, ErrNoCodeMatch) {
		t.Fatalf("unknown target answered %v", err)
	}
}
