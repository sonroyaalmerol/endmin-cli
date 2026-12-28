package projectcheck

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func projectTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func labels(commands []Command) []string {
	var out []string
	for _, cmd := range commands {
		out = append(out, cmd.Dir+":"+cmd.Name)
	}
	return out
}

func TestTouchedNamesOnlyProjectsThatHoldAChange(t *testing.T) {
	root := projectTree(t, map[string]string{
		"go.mod":                      "module m\n",
		"web/package.json":            `{"scripts":{"test":"vitest"}}`,
		"web/src/a.test.js":           "",
		"web/testdata/x/Cargo.toml":   "",
		"api/pytest.ini":              "",
		"api/test_a.py":               "",
		"api/sub/test_b.py":           "",
		"other/.git/HEAD":             "",
		"other/test_c.py":             "",
		"a/b/c/d/e/f/deep/Cargo.toml": "",
	})
	for file, want := range map[string][]string{
		"main.go":                   nil,
		"web/src/a.js":              {"web:npm-test"},
		"web/testdata/x/src/lib.rs": {"web:npm-test"},
		"web/tests/a.js":            {"web:npm-test"},
		"api/sub/b.py":              {"api:pytest-test"},
		"other/c.py":                nil,
		"../outside/test_a.py":      nil,
		"a/b/c/d/e/f/deep/lib.rs":   {"a/b/c/d/e/f/deep:cargo-build", "a/b/c/d/e/f/deep:cargo-test"},
	} {
		if got := labels(Touched(root, []string{file})); !slices.Equal(got, want) {
			t.Errorf("Touched(%s) = %q, want %q", file, got, want)
		}
	}
}

func TestATestFileBelowItsProjectIsNotAProjectOfItsOwn(t *testing.T) {
	root := projectTree(t, map[string]string{
		"web/package.json":   `{"scripts":{"test":"vitest"}}`,
		"web/src/a.test.js":  "",
		"api/test_a.py":      "",
		"api/sub/test_b.py":  "",
		"api/own/pytest.ini": "",
	})
	got, err := Projects(root)
	if want := []string{"api:pytest-test", "api/own:pytest-test", "web:npm-test"}; err != nil || !slices.Equal(labels(got), want) {
		t.Errorf("Projects = %q, %v, want %q", labels(got), err, want)
	}
}

func TestEveryProjectRunsSomethingForAKind(t *testing.T) {
	commands := []Command{
		{Dir: "a", Name: "go-vet", Kind: "lint"}, {Dir: "a", Name: "go-lint", Kind: "lint"}, {Dir: "a", Name: "go-test", Kind: KindTest},
		{Dir: "b", Name: "npm-test", Kind: KindTest},
		{Dir: "c", Name: "npm-typecheck", Kind: KindBuild},
	}
	got := OfKind(commands, "lint")
	want := []Request{{Dir: "a", Runner: "go", Kind: "lint"}, {Dir: "b", Runner: "npm", Kind: KindTest}, {Dir: "c", Runner: "npm", Kind: "typecheck"}}
	if !slices.EqualFunc(got, want, func(a, b Request) bool { return a.Dir == b.Dir && a.Runner == b.Runner && a.Kind == b.Kind }) {
		t.Errorf("OfKind = %+v, want %+v", got, want)
	}
}
