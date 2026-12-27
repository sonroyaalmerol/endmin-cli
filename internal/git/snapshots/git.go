package snapshots

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots/plumb"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

const (
	gitTimeout = 2 * time.Minute
	// packTimeout is for compressing the objects of a whole project.
	packTimeout = 30 * time.Minute
)

// ErrNoRepository says the project is not in a Git repository.
var ErrNoRepository = errors.New("snapshots: the project is not in a Git repository")

// cleanEnv is env without what would point git at some other repository.
func cleanEnv(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+8)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(name) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_PREFIX", "GIT_OPTIONAL_LOCKS":
			continue
		}
		out = append(out, entry)
	}
	// Without it, even git status writes to the index.
	return append(out, "GIT_OPTIONAL_LOCKS=0")
}

type command struct {
	dir   string
	env   []string
	stdin []byte
	// timeout is gitTimeout unless it is longer.
	timeout time.Duration
	cli     bool
}

func (c command) git(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, max(c.timeout, gitTimeout))
	defer cancel()
	if !c.cli && !git.UsesCLI() {
		return plumb.Run(ctx, c.dir, c.stdin, c.env, args)
	}
	// Neither hooks nor a monitor the user configured for their own work.
	argv := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.quotePath=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)
	cmd := exec.CommandContext(ctx, "git", argv...)
	cmd.Dir, cmd.Env = c.dir, c.env
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	process.PrepareCmd(cmd)
	cmd.Cancel = func() error { return process.KillCmdGroup(cmd) }
	cmd.WaitDelay = process.KillGrace
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}

// project is a directory to snapshot: the working tree of a repository of the
// user, or one without Git, which has no common.
type project struct {
	root   string
	gitDir string
	common string // gitDir, or what it shares with other worktrees
	format string // of object names, such as sha1
	env    []string
}

func find(ctx context.Context, dir string, env []string) (project, error) {
	env = cleanEnv(env)
	out, err := command{dir: dir, env: env}.git(ctx, "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir", "--show-object-format")
	if err != nil {
		if ctx.Err() != nil {
			return project{}, ctx.Err()
		}
		return project{}, fmt.Errorf("%w: %w", ErrNoRepository, err)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) != 4 || lines[0] == "" {
		return project{}, ErrNoRepository
	}
	path := func(i int) string { return filepath.FromSlash(strings.TrimSpace(lines[i])) }
	return project{root: path(0), gitDir: path(1), common: path(2), format: strings.TrimSpace(lines[3]), env: env}, nil
}

// create makes a bare repository at dir, unless it is there, that finds the
// objects of p without copying them. config are more settings for it.
func (p project) create(ctx context.Context, dir string, config string) error {
	if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if _, err := (command{dir: dir, env: p.env}).git(ctx, "init", "--quiet", "--bare", "--template=", "--object-format="+p.format, "."); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, "config"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(config)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "info"), 0o700); err != nil {
		return err
	}
	if p.common == "" {
		return os.WriteFile(filepath.Join(dir, "ready"), []byte(p.root+"\n"), 0o600)
	}
	alternates := filepath.ToSlash(filepath.Join(p.common, "objects")) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "objects", "info", "alternates"), []byte(alternates), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "ready"), []byte(p.root+"\n"), 0o600)
}

// follow copies a file of the project's .git, which may not be there.
func (p project) follow(from, to string) error {
	data, err := os.ReadFile(filepath.Join(p.common, from))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(to, data, 0o600)
}
