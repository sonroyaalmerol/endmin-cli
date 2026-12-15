package llm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestDiscardGuardRefusesGitCommandsThatDropUncommittedWork(t *testing.T) {
	for _, command := range []string{
		"git restore README.md",
		"git restore --worktree --staged a.go",
		"git checkout -- README.md",
		"git checkout .",
		"git checkout -f main",
		"git checkout HEAD -- a.go",
		"git reset --hard",
		"git reset --hard HEAD~1",
		"git stash",
		"git stash push -m x",
		"git stash drop",
		"git clean -fd",
		"git switch --discard-changes main",
		"git -C sub restore a.go",
		"go build ./... && git restore README.md && git status --short",
		"bash -c 'git checkout -- README.md'",
	} {
		if _, refused := discardingGit(command); !refused {
			t.Errorf("%q was allowed; it discards uncommitted changes and must be refused", command)
		}
	}
}

func TestDiscardGuardAllowsGitCommandsThatKeepWork(t *testing.T) {
	for _, command := range []string{
		"git status --short",
		"git diff README.md",
		"git restore --staged a.go",
		"git checkout main",
		"git checkout -b feature",
		"git reset a.go",
		"git reset --soft HEAD~1",
		"git stash list",
		"git stash show -p",
		"git clean -n",
		"git clean --dry-run -d",
		"git switch main",
		"echo 'git restore a.go'",
		"grep -rn 'git checkout --' docs",
	} {
		if text, refused := discardingGit(command); refused {
			t.Errorf("%q was refused (%s); it keeps uncommitted work and must run", command, text)
		}
	}
}

func TestBashRefusesADiscardEvenWithTheShellGuardOff(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	path := filepath.Join(dir, "README.md")
	if err := os.WriteFile(path, []byte("committed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	if err := os.WriteFile(path, []byte("user edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := bashTool(workspace{root: dir, guard: ShellGuardOff})
	out, err := tool.Run(t.Context(), json.RawMessage(`{"command":"git restore README.md"}`))
	if err == nil {
		t.Fatalf("bash git restore ran (%q); want it refused before it starts", out)
	}
	if !strings.Contains(err.Error(), "edit_file") {
		t.Fatalf("refusal = %q, want it to point at edit_file for undoing the worker's own edits", err)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || string(data) != "user edit\n" {
		t.Fatalf("README.md after the refused restore = %q, %v; want the uncommitted edit kept", data, readErr)
	}
}
