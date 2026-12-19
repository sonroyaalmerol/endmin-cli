package codegraph

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeclSourceReturnsOnlyTheDeclarationNumberedLikeReadFile(t *testing.T) {
	root := t.TempDir()
	source := "package retry\n\nfunc Retry(n int) int {\n\treturn n\n}\n\nfunc Other() {}\n"
	if err := os.WriteFile(filepath.Join(root, "retry.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := DeclSource(root, Decl{File: "retry.go", Line: 3, EndLine: 5})
	if err != nil {
		t.Fatal(err)
	}
	want := "     3\tfunc Retry(n int) int {\n     4\t\treturn n\n     5\t}\n"
	if got != want {
		t.Fatalf("DeclSource = %q, want lines 3-5 only, numbered like read_file: %q", got, want)
	}
}

func TestDeclSourceCapsALongBody(t *testing.T) {
	root := t.TempDir()
	body := "package big\n\nfunc Big() {\n" + strings.Repeat("\tx()\n", MaxDeclSourceLines+50) + "}\n"
	if err := os.WriteFile(filepath.Join(root, "big.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	end := 3 + MaxDeclSourceLines + 51
	got, err := DeclSource(root, Decl{File: "big.go", Line: 3, EndLine: end})
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(got, "\n"); lines != MaxDeclSourceLines+1 {
		t.Fatalf("DeclSource of a %d-line body gave %d lines, want %d plus one omission note", end-2, lines, MaxDeclSourceLines)
	}
	if !strings.Contains(got, "read_file") {
		t.Fatalf("the omission note %q should point at read_file for the rest", got[strings.LastIndex(got[:len(got)-1], "\n")+1:])
	}
}

func TestDeclSourceRefusesAFileOutsideTheRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "repo")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	// The file exists, so only the root check can refuse it.
	if err := os.WriteFile(filepath.Join(parent, "outside.go"), []byte("package secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := DeclSource(root, Decl{File: "../outside.go", Line: 1, EndLine: 1}); err == nil {
		t.Fatalf("DeclSource read %q from a file outside the graph root", got)
	}
}
