package codegraph

import (
	"slices"
	"strings"
	"testing"
)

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
			{Name: "Run", Kind: KindFunc, Line: 12, EndLine: 14},
			{Name: "Apply", Recv: "Alpha", Kind: KindMethod, Line: 8, EndLine: 8},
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
