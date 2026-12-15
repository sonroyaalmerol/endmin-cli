package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	worktreeTimeout  = 120 * time.Second
	worktreeCap      = 8 << 20
	worktreeDirName  = "workflow-worktrees"
	cleanupTimeout   = 60 * time.Second
	worktreeBaseName = "HEAD"
)

var ErrNoGit = errors.New("checks: the baseline needs a Git repository with a HEAD commit")

func WithBaseline(ctx context.Context, root, agentDir string, env []string, fn func(dir string) error) (err error) {
	dir, err := addWorktree(ctx, root, agentDir, env)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, removeWorktree(context.WithoutCancel(ctx), root, dir, env))
	}()
	return fn(dir)
}

func addWorktree(ctx context.Context, root, agentDir string, env []string) (string, error) {
	if _, err := git(ctx, root, env, "rev-parse", "--verify", worktreeBaseName); err != nil {
		return "", fmt.Errorf("%w: %s", ErrNoGit, root)
	}
	base := filepath.Join(agentDir, worktreeDirName)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	dir := filepath.Join(base, randomName())
	if _, err := git(ctx, root, env, "worktree", "prune"); err != nil {
		return "", err
	}
	if _, err := git(ctx, root, env, "worktree", "add", "--detach", dir, worktreeBaseName); err != nil {
		return "", err
	}
	return dir, nil
}

func removeWorktree(parent context.Context, root, dir string, env []string) error {
	if dir == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, cleanupTimeout)
	defer cancel()
	var err error
	if _, runErr := git(ctx, root, env, "worktree", "remove", "--force", dir); runErr != nil {
		err = runErr
	}
	err = errors.Join(err, os.RemoveAll(dir))
	if _, pruneErr := git(ctx, root, env, "worktree", "prune"); pruneErr != nil {
		err = errors.Join(err, pruneErr)
	}
	return err
}

func git(ctx context.Context, dir string, env []string, args ...string) (basepkg.RunResult, error) {
	argv := append([]string{"git"}, args...)
	result, err := basepkg.RunCommand(ctx, dir, argv, env, worktreeTimeout, worktreeCap)
	if err != nil {
		return result, err
	}
	if result.Code != 0 {
		return result, fmt.Errorf("%w: git %s exited with code %d", ErrNoGit, strings.Join(args, " "), result.Code)
	}
	return result, nil
}

func randomName() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("wt-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw[:])
}
