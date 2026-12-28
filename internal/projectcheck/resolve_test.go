package projectcheck

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestMixedProjectRequiresRunner(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":       "module calc\n",
		"Cargo.toml":   "[package]\n",
		"package.json": `{"scripts":{"test":"test-runner","build":"compile","typecheck":"tsc" }}`,
		"Makefile":     "test:\n",
		"Taskfile.yml": "tasks:\n  test:\n",
		"pytest.ini":   "[pytest]\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (Request{Kind: "test"}).Argv(root); err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("ambiguous choice: %v", err)
	}
	for _, tc := range []struct {
		runner, kind, filter string
		want                 []string
	}{
		{"npm", "test", "", []string{"npm", "run", "test"}},
		{"npm", "typecheck", "", []string{"npm", "run", "typecheck"}},
		{"make", "test", "", []string{"make", "test"}},
		{"task", "test", "", []string{"task", "test"}},
		{"pytest", "test", "foo or bar", []string{"pytest", "-k=foo or bar"}},
		{"node", "test", "addition", []string{"node", "--test", "--test-name-pattern=addition"}},
		{"cargo", "test", "add", []string{"cargo", "test", "add"}},
	} {
		got, err := (Request{Runner: tc.runner, Kind: tc.kind, Run: tc.filter}).Argv(root)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("%s %s: got %q, %v, want %q", tc.runner, tc.kind, got, err, tc.want)
		}
	}
	for _, runner := range []string{"cargo", "make", "npm", "task", "unknown"} {
		if _, err := (Request{Runner: runner, Kind: "test", Run: "--help"}).Argv(root); err == nil {
			t.Errorf("%s accepted a flag or ignored an unsupported filter", runner)
		}
	}
}

func TestWorkspaceChecksDoNotRunUnapprovedOverrides(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".endmin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".endmin", "checks.json"), []byte(`[{"name":"test","kind":"test","argv":["custom"]}]`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Request{Kind: "test"}).Argv(root); err == nil {
		t.Fatal("a project-defined command was offered outside the workflow approval path")
	}
}

// A Go project with a golangci config lints with golangci-lint: go vet alone
// passes what its linters reject.
func TestLintUsesGolangciWhenTheProjectConfiguresIt(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "GOBIN", "GOPATH"} {
		t.Setenv(name, "")
	}
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module calc\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := (Request{Kind: "lint"}).Argv(root); err != nil || !slices.Equal(got, []string{"go", "vet", "./..."}) {
		t.Fatalf("no golangci config: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(root, ".golangci.yml"), []byte("version: \"2\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The command is named even when missing, so running it reaches the
	// installer rather than go vet running instead.
	if got, err := (Request{Kind: "lint"}).Argv(root); err != nil || !slices.Equal(got, []string{"golangci-lint", "run", "./..."}) {
		t.Fatalf("configured but missing: %q, %v", got, err)
	}
	if slices.ContainsFunc(Detect(root), func(c Command) bool { return c.Name == "go-lint" }) {
		t.Fatal("go-lint detected without golangci-lint installed")
	}
	if got := Programs(root); !slices.Equal(got, []string{"go", "golangci-lint"}) {
		t.Fatalf("programs = %q", got)
	}
	name := "golangci-lint"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := (Request{Kind: "lint", Packages: []string{"./internal/..."}}).Argv(root)
	if err != nil || !slices.Equal(got, []string{"golangci-lint", "run", "./internal/..."}) {
		t.Fatalf("configured: %q, %v", got, err)
	}
	if got, err := (Request{Kind: "vet"}).Argv(root); err != nil || got[1] != "vet" {
		t.Fatalf("vet still runs go vet: %q, %v", got, err)
	}
	if !slices.ContainsFunc(Detect(root), func(c Command) bool { return c.Name == "go-lint" && c.Kind == "lint" }) {
		t.Fatalf("workflow checks miss golangci-lint: %+v", Detect(root))
	}
}

func TestMixedProjectGoOptionsSelectOnlyAvailableGo(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Taskfile.yml"), []byte("tasks:\n  test:\n"), 0600); err != nil {
		t.Fatal(err)
	}
	focused := Request{Kind: KindTest, Packages: []string{"./calc"}, Run: "TestAdd"}
	if _, err := focused.Argv(root); err == nil {
		t.Fatal("inferred Go without a Go project")
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/calc\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := focused.Argv(root)
	if err != nil || !slices.Equal(got, []string{"go", "test", "-count=1", "-run", "TestAdd", "./calc"}) {
		t.Fatalf("focused %q %v", got, err)
	}
	got, err = Request{Kind: KindTest, Race: true}.Argv(root)
	if err != nil || !slices.Equal(got, []string{"go", "test", "-count=1", "-race", "./..."}) {
		t.Fatalf("race %q %v", got, err)
	}
	focused.Runner = "task"
	if _, err := focused.Argv(root); err == nil {
		t.Fatal("ignored explicit runner")
	}
}
