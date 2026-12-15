package workflow

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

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
