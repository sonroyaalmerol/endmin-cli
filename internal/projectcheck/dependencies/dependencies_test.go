package dependencies_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck/dependencies"
)

func inspect(t *testing.T, name string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for file, body := range files {
		path := filepath.Join(root, filepath.FromSlash(file))
		must.OK(t, errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(body), 0o600)))
	}
	report, err := dependencies.Inspect(t.Context(), root, name)
	must.OK(t, err)
	return report.String()
}

func TestInspectNamesVersionsDependentsAndImporters(t *testing.T) {
	cases := map[string]struct {
		name  string
		files map[string]string
		want  []string
		not   []string
	}{
		"go": {"example.com/lib", map[string]string{
			"go.mod":           "module m\n\ngo 1.24\n\nrequire (\n\texample.com/lib v1.2.3 // indirect\n\texample.com/library v1.9.0\n)\n\nreplace example.com/lib => ../lib\n",
			"a/a.go":           "package a\n\nimport (\n\tx \"example.com/lib/sub\"\n)\n",
			"b/b.go":           "package b\n\nimport \"example.com/library\"\n",
			"vendor/v/v.go":    "package v\n\nimport \"example.com/lib\"\n",
			"nested/go.mod":    "module n\n\nrequire example.com/lib v1.1.0\n",
			"nested/README.md": "example.com/lib",
		}, []string{"declared go.mod: example.com/lib v1.2.3 (indirect", "replaced by ../lib", "declared nested/go.mod: example.com/lib v1.1.0", "imported by 1 files: a/a.go"}, []string{"v1.9.0", "b/b.go", "vendor"}},
		"npm": {"left-pad", map[string]string{
			"package.json":      `{"devDependencies":{"left-pad":"^1.0.0"}}`,
			"package-lock.json": `{"packages":{"":{"devDependencies":{"left-pad":"^1.0.0"}},"node_modules/left-pad":{"version":"1.3.0"},"node_modules/old":{"version":"2.0.0","dependencies":{"left-pad":"^0.1.0"}},"node_modules/old/node_modules/left-pad":{"version":"0.1.0"}}}`,
			"src/a.ts":          `import pad from "left-pad";`,
			"src/b.js":          `const other = require("left-pad-two");`,
			"yarn.lock":         "",
		}, []string{"declared package.json: ^1.0.0 (devDependencies)", "1.3.0 (node_modules/left-pad), required by this project", "0.1.0 (node_modules/old/node_modules/left-pad), required by old", "imported by 1 files: src/a.ts", "not read: yarn.lock"}, []string{"b.js"}},
		"cargo": {"serde_json", map[string]string{
			"Cargo.toml":  "[package]\nname = \"m\"\n\n[dependencies]\nserde_json = { version = \"1\", features = [] }\n",
			"Cargo.lock":  "[[package]]\nname = \"m\"\nversion = \"0.1.0\"\ndependencies = [\"serde_json\"]\n\n[[package]]\nname = \"serde_json\"\nversion = \"1.0.9\"\n",
			"src/main.rs": "fn main() { serde_json::to_string(&1); }\n",
		}, []string{"declared Cargo.toml: version 1 (dependencies)", "resolved Cargo.lock: 1.0.9, required by m 0.1.0", "src/main.rs"}, nil},
		"python": {"typing-extensions", map[string]string{
			"pyproject.toml":   "[project]\ndependencies = [\"typing_extensions>=4\"]\n",
			"uv.lock":          "[[package]]\nname = \"pydantic\"\nversion = \"2.0\"\ndependencies = [{ name = \"typing-extensions\" }]\n\n[[package]]\nname = \"typing-extensions\"\nversion = \"4.9\"\n",
			"requirements.txt": "typing-extensions[x]==4.9 # pinned\n",
			"app.py":           "from typing_extensions import Self\n",
		}, []string{"declared pyproject.toml: >=4 (dependencies)", "declared requirements.txt: ==4.9", "resolved uv.lock: 4.9, required by pydantic 2.0", "app.py"}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := inspect(t, tc.name, tc.files)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("report lacks %q:\n%s", want, got)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(got, not) {
					t.Errorf("report holds %q:\n%s", not, got)
				}
			}
		})
	}
}

func TestInspectSaysWhenNothingUsesTheName(t *testing.T) {
	if _, err := dependencies.Inspect(t.Context(), t.TempDir(), "absent"); !errors.Is(err, dependencies.ErrNotUsed) {
		t.Fatalf("err = %v, want ErrNotUsed", err)
	}
}
