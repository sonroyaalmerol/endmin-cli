package checks_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/checks"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func names(list []checks.Check) []string {
	out := make([]string, 0, len(list))
	for _, check := range list {
		out = append(out, check.Name)
	}
	return out
}

func TestDetectGoModule(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module fix\n\ngo 1.27\n")
	list, err := checks.DetectWithError(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"go-build", "go-vet", "go-test"}) {
		t.Fatalf("checks = %v", names(list))
	}
	if list[2].Kind != checks.KindTest || !slices.Equal(list[2].Argv, []string{"go", "test", "-json", "-count=1", "./..."}) {
		t.Fatalf("go-test = %+v", list[2])
	}
	if list[0].Source != checks.SourceAuto {
		t.Fatalf("source = %q", list[0].Source)
	}
}

func TestDetectPackageScripts(t *testing.T) {
	root := t.TempDir()
	body, err := json.Marshal(map[string]any{"scripts": map[string]string{"build": "tsc", "test": "vitest", "lint": "eslint ."}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "package.json"), string(body))
	list, err := checks.DetectWithError(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"npm-build", "npm-test", "npm-lint"}) {
		t.Fatalf("checks = %v", names(list))
	}
	if !slices.Equal(list[1].Argv, []string{"npm", "run", "test"}) {
		t.Fatalf("npm-test = %+v", list[1])
	}
}

func TestDetectMakeTargets(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "Makefile"), "all: build\n\nbuild:\n\tgo build ./...\n\ntest:\n\tgo test ./...\n\ndocs:\n\t@echo docs\n")
	list, err := checks.DetectWithError(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"make-build", "make-test"}) {
		t.Fatalf("checks = %v", names(list))
	}
}

func TestDetectOverride(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module fix\n")
	write(t, filepath.Join(root, ".endmin", "checks.json"), `[{"name":"unit","argv":["go","test","./pkg"],"kind":"test","timeoutMs":1000}]`)
	list, err := checks.DetectWithError(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(list), []string{"unit"}) {
		t.Fatalf("checks = %v", names(list))
	}
	if list[0].Source != checks.SourceProject || list[0].TimeoutMS != 1000 || !checks.HasProject(list) {
		t.Fatalf("override = %+v", list[0])
	}
}

func TestDetectOverrideRejectsInvalid(t *testing.T) {
	for name, body := range map[string]string{
		"not an array":    `{"name":"a"}`,
		"empty argv":      `[{"name":"a","argv":[]}]`,
		"empty command":   `[{"name":"a","argv":[" "]}]`,
		"missing name":    `[{"name":"","argv":["true"]}]`,
		"unknown kind":    `[{"name":"a","argv":["true"],"kind":"deploy"}]`,
		"duplicate names": `[{"name":"a","argv":["true"]},{"name":"a","argv":["false"]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, filepath.Join(root, ".endmin", "checks.json"), body)
			if _, err := checks.DetectWithError(root); err == nil {
				t.Fatal("an invalid override must fail")
			}
			if list := checks.Detect(root); list != nil {
				t.Fatalf("Detect = %+v, want nil", list)
			}
		})
	}
}

func TestDetectRepoRoot(t *testing.T) {
	list, err := checks.DetectWithError(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	got := names(list)
	for _, want := range []string{"go-build", "go-vet", "go-test"} {
		if !slices.Contains(got, want) {
			t.Fatalf("checks = %v, want %s", got, want)
		}
	}
}

func TestSelectRejectsUnknown(t *testing.T) {
	list := []checks.Check{{Name: "go-test", Kind: checks.KindTest, Argv: []string{"go", "test", "./..."}}}
	if _, err := checks.Select(list, []string{"nope"}); err == nil {
		t.Fatal("an unknown check must fail")
	}
	got, err := checks.Select(list, []string{"go-test"})
	if err != nil || len(got) != 1 || got[0].Name != "go-test" {
		t.Fatalf("select = %v %v", got, err)
	}
}

func TestGitAvailable(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
}
