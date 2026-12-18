// Package gitx is every Git operation of endmin in one place. It runs the git
// program when the machine has one, and otherwise does the same with go-git,
// so nothing needs Git installed. ENDMIN_GIT=go uses go-git even where git is
// installed, and ENDMIN_GIT=cli never uses it.
package gitx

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

// ModeEnv chooses the backend: "go" or "cli"; empty chooses by whether git is
// installed.
const ModeEnv = "ENDMIN_GIT"

// ErrNoRepository says a directory is in no Git repository.
var ErrNoRepository = errors.New("gitx: not in a Git repository")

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
	switch strings.ToLower(strings.TrimSpace(os.Getenv(ModeEnv))) {
	case "go", "go-git", "gogit":
		return false
	case "cli", "git":
		return true
	}
	return Installed()
}

// CLI says whether this Git runs the git program.
func (g *Git) CLI() bool { return g.cli }
