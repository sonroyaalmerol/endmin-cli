// Package git is every Git operation of endmin in one place. It uses go-git, so
// nothing needs Git installed. ENDMIN_GIT=cli runs the git program instead.
//
// go-git has three limits. It cannot repack, so packGone and the other packing
// in the snapshots package run the git program where it is installed, unless
// ENDMIN_GIT=go. It runs no credential.helper of git config, so of what Git
// itself saved, remote.go reads only the file of the store helper. goStatus
// detects no renames.
package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const ModeEnv = "ENDMIN_GIT"

// ErrNoRepository says a directory is in no Git repository.
var ErrNoRepository = errors.New("git: not in a Git repository")

// Exec runs git with args in dir and returns what it printed; a nonzero exit
// is an error that holds what it wrote to stderr.
type Exec func(ctx context.Context, dir string, env []string, stdin []byte, args ...string) ([]byte, error)

// Git works on the repository that holds Dir.
type Git struct {
	Dir string
	// Env is the environment of git commands; nil inherits endmin's.
	Env  []string
	exec Exec
	cli  bool
}

// Option sets up a Git.
type Option func(*Git)

// WithExec runs git commands through run, which tests use to stand in for
// git; it also means the git program is used.
func WithExec(run Exec) Option {
	return func(g *Git) { g.exec, g.cli = run, true }
}

// WithEnv sets the environment of git commands.
func WithEnv(env []string) Option {
	return func(g *Git) { g.Env = env }
}

// Open is the Git of dir.
func Open(dir string, opts ...Option) *Git {
	g := &Git{Dir: dir, cli: UsesCLI()}
	for _, opt := range opts {
		opt(g)
	}
	if g.exec == nil {
		g.exec = runGit
	}
	// go-git expands Windows short names (such as RUNNER~1) in its root.
	if runtime.GOOS == "windows" {
		if full, err := filepath.EvalSymlinks(dir); err == nil {
			g.Dir = full
		}
	}
	return g
}

var (
	installedOnce sync.Once
	installed     bool
)

// Installed says whether the machine has the git program.
func Installed() bool {
	installedOnce.Do(func() {
		_, err := exec.LookPath("git")
		installed = err == nil
	})
	return installed
}

// UsesCLI says whether Git operations run the git program.
func UsesCLI() bool {
	m := mode()
	return m == "cli" || m == "git"
}

func MayUseCLI() bool {
	switch mode() {
	case "go", "go-git", "gogit":
		return false
	}
	return Installed()
}

func mode() string { return strings.ToLower(strings.TrimSpace(os.Getenv(ModeEnv))) }

// CLI says whether this Git runs the git program.
func (g *Git) CLI() bool { return g.cli }
