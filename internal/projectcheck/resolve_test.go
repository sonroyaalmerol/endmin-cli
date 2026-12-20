package projectcheck

import (
	"os"
	"path/filepath"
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
