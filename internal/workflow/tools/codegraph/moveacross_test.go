package codegraph_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
)

func goModule(t *testing.T, files map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files = maps.Clone(files)
	files["go.mod"] = "module example.org/m\n\ngo 1.22\n"
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func moveSymbol(t *testing.T, root, path, line, symbol, destination string) error {
	t.Helper()
	tools := semantic(t, missingServer)
	tools.Writes = true
	request := `{"mode":"preview","symbol":"` + symbol + `","path":"` + path + `","line":` + line + `,"destination":"` + destination + `"}`
	if _, err := semanticRun(t, t.Context(), tools, root, codegraph.CodeRenameTool, request); err != nil {
		return err
	}
	_, err := semanticRun(t, t.Context(), tools, root, codegraph.CodeRenameTool, strings.Replace(request, "preview", "apply", 1))
	return err
}

func vetModule(t *testing.T, root string) {
	t.Helper()
	tool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go unavailable")
	}
	cmd := exec.Command(tool, "vet", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the module no longer builds: %v\n%s", err, out)
	}
}

func TestMoveAcrossPackagesKeepsTheModuleBuilding(t *testing.T) {
	root := goModule(t, map[string]string{
		"a/a.go":            "package a\n\nimport \"fmt\"\n\nfunc Local() string { return Name(1) }\n\nfunc other(b int) int { return b }\n\nvar _ = other\n\n// Name formats n.\nfunc Name(n int) string { return fmt.Sprint(n) }\n",
		"a/a_test.go":       "package a\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) { _ = Name(2) }\n",
		"a/x_test.go":       "package a_test\n\nimport (\n\t\"testing\"\n\n\t\"example.org/m/a\"\n)\n\nfunc TestX(t *testing.T) { _ = a.Name(3) }\n",
		"b/b.go":            "package b\n\n// B is kept.\nconst B = 1\n",
		"b/b_test.go":       "package b\n\nimport (\n\t\"testing\"\n\n\t\"example.org/m/a\"\n)\n\nfunc TestB(t *testing.T) { _ = a.Name(B) }\n",
		"c/c.go":            "package c\n\nimport old \"example.org/m/a\"\n\nvar Both = old.Name(1) + old.Local()\n\nfunc shadow() string {\n\told := struct{ Name string }{}\n\treturn old.Name\n}\n\nvar _ = shadow\n",
		"c/c_plan9.go":      "package c\n\nimport \"example.org/m/a\"\n\nvar Plan = a.Name(9)\n",
		"cmd/tool/main.go":  "package main\n\nimport (\n\t\"example.org/m/a\"\n)\n\nfunc main() { println(a.Name(4)) }\n",
		"a/testdata/bad.go": "not Go\n",
	})
	if err := moveSymbol(t, root, "a/a.go", "12", "Name", "b/b.go"); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"a/a.go":           "return b.Name(1)",
		"a/a_test.go":      "b.Name(2)",
		"a/x_test.go":      "b.Name(3)",
		"b/b.go":           "// Name formats n.\nfunc Name(n int)",
		"b/b_test.go":      "_ = Name(B)",
		"c/c.go":           "b.Name(1) + old.Local()",
		"c/c_plan9.go":     "b.Name(9)",
		"cmd/tool/main.go": "b.Name(4)",
	} {
		if got := contents(t, filepath.Join(root, filepath.FromSlash(file))); !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", file, want, got)
		}
	}
	for _, file := range []string{"a/a.go", "b/b_test.go", "a/x_test.go", "c/c_plan9.go", "cmd/tool/main.go"} {
		got := contents(t, filepath.Join(root, filepath.FromSlash(file)))
		if strings.Contains(got, `"example.org/m/a"`) || file == "a/a.go" && strings.Contains(got, `"fmt"`) {
			t.Errorf("%s keeps an import it no longer uses:\n%s", file, got)
		}
	}
	vetModule(t, root)
}

func TestMoveAcrossPackagesTakesTheMethodsOfAType(t *testing.T) {
	root := goModule(t, map[string]string{
		"a/a.go":    "package a\n\nimport \"example.org/m/b\"\n\ntype Pair[K any] struct {\n\tkey K\n\tUnit\n\tsize b.Size\n}\n\ntype Unit struct{ N int }\n\nfunc New() Unit { return Unit{} }\n",
		"a/more.go": "package a\n\nimport \"strings\"\n\nfunc (p *Pair[K]) Upper() string { return strings.ToUpper(p.low()) }\n\nfunc (p Pair[K]) low() string { _ = p.key; _ = New(); return \"x\" }\n\nconst Rest = 1\n",
		"b/b.go":    "package b\n\ntype Size int\n",
		"c/c.go":    "package c\n\nimport \"example.org/m/a\"\n\ntype C struct{ *a.Pair[int] }\n\nfunc (c C) Up() string { return c.Pair.Upper() }\n",
	})
	if err := moveSymbol(t, root, "a/a.go", "5", "Pair", "b/b.go"); err != nil {
		t.Fatal(err)
	}
	moved := contents(t, filepath.Join(root, "b", "b.go"))
	for _, want := range []string{"\ta.Unit\n", "size Size", "Upper() string", "low() string", "a.New()", `"strings"`} {
		if !strings.Contains(moved, want) {
			t.Errorf("b.go lacks %q:\n%s", want, moved)
		}
	}
	vetModule(t, root)
}

func TestMoveAcrossPackagesRefusesWhatWouldNotBuild(t *testing.T) {
	const b = "package b\n\nconst B = 1\n"
	for name, tt := range map[string]struct {
		files map[string]string
		want  string
	}{
		"an import cycle": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() int { return Help() }\n\nfunc Help() int { return 1 }\n\nvar Used = Move()\n", "b/b.go": b,
		}, "import cycle"},
		"a cycle through a third package": {map[string]string{
			"a/a.go": "package a\n\nimport \"example.org/m/c\"\n\nfunc Move() int { return c.C }\n", "b/b.go": b,
			"c/c.go": "package c\n\nimport \"example.org/m/b\"\n\nconst C = b.B\n",
		}, "import cycle"},
		"an unexported dependency": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() int { return help() }\n\nfunc help() int { return 1 }\n", "b/b.go": b,
		}, "help, which is not exported"},
		"an unexported field used outside": {map[string]string{
			"a/a.go": "package a\n\ntype Move struct{ n int }\n\nfunc Read(m Move) int { return m.n }\n", "b/b.go": b,
		}, "uses n, which is not exported"},
		"an unexported field used inside": {map[string]string{
			"a/a.go": "package a\n\nfunc Move(t T) int { return t.n }\n\ntype T struct{ n int }\n", "b/b.go": b,
		}, "uses n, which is not exported"},
		"a name the destination has": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() {}\n", "b/b.go": b, "b/m_test.go": "package b\n\nfunc Move() {}\n",
		}, "already means something"},
		"a main destination with callers": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() {}\n\nfunc Use() { Move() }\n", "b/b.go": "package main\n\nfunc main() {}\n",
		}, "a main package"},
		"an internal package out of reach": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() {}\n\nfunc Use() { Move() }\n", "b/internal/x/x.go": "package x\n", "b/b.go": b,
		}, "may not import the internal package"},
		"a shadowed package name": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() {}\n\nfunc Use(b int) { Move() }\n", "b/b.go": b,
		}, "uses the name b"},
		"a shadowed symbol name": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() {}\n", "b/b.go": "package b\n\nimport \"example.org/m/a\"\n\nfunc B() {\n\tMove := 1\n\ta.Move()\n\t_ = Move\n}\n",
		}, "uses the name Move"},
		"a dot import": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() {}\n", "b/b.go": b, "c/c.go": "package c\n\nimport . \"example.org/m/a\"\n\nfunc C() { Move() }\n",
		}, "with a dot"},
		"a generated caller": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() {}\n", "b/b.go": b, "c/c.go": "// Code generated by x. DO NOT EDIT.\n\npackage c\n\nimport \"example.org/m/a\"\n\nfunc C() { a.Move() }\n",
		}, "is generated"},
		"a file that does not parse": {map[string]string{
			"a/a.go": "package a\n\nfunc Move() {}\n", "b/b.go": b, "c/c.go": "package\n",
		}, "cannot tell what this file imports"},
	} {
		t.Run(name, func(t *testing.T) {
			root, line, destination := goModule(t, tt.files), "3", "b/b.go"
			if strings.Contains(tt.files["a/a.go"], "import ") {
				line = "5"
			}
			if tt.files["b/internal/x/x.go"] != "" {
				destination = "b/internal/x/x.go"
			}
			err := moveSymbol(t, root, "a/a.go", line, "Move", destination)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to say %q", err, tt.want)
			}
			for file, text := range tt.files {
				if got := contents(t, filepath.Join(root, filepath.FromSlash(file))); got != text {
					t.Fatalf("%s changed to:\n%s", file, got)
				}
			}
		})
	}
}
