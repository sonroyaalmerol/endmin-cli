package shell_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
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
		"zsh -oextendedglob -c 'git checkout -- .'",
		"bash -login -c 'git checkout -- .'",
		"bash -noprofile -c 'git checkout -- .'",
		"bash -rcfile rc -c 'git checkout -- .'",
		"sh -onoglob -c 'git checkout -- .'",
		"zsh -fO -c 'git checkout -- .'",
		"sh -oerrexit -c 'git checkout -- .'",
		"sh -onounset -c 'git checkout -- .'",
		"zsh -rcfile 'git checkout -- .'",
		"bash -e -rcfile 'git checkout -- .'",
	} {
		if shell.Assess(shell.Sh, command, shell.Where{Root: t.TempDir()}).Discards == "" {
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
		if text := shell.Assess(shell.Sh, command, shell.Where{Root: t.TempDir()}).Discards; text != "" {
			t.Errorf("%q was refused (%s); it keeps uncommitted work and must run", command, text)
		}
	}
}
