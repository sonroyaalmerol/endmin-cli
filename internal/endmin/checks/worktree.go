package checks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/procexec"
)

const (
	worktreeTimeout  = 120 * time.Second
	worktreeCap      = 8 << 20
	worktreeDirName  = "workflow-worktrees"
	cleanupTimeout   = 60 * time.Second
	worktreeBaseName = "HEAD"
)

var ErrNoGit = errors.New("checks: the baseline needs a Git repository with a HEAD commit")

func WithBaseline(ctx context.Context, root, agentDir string, fn func(dir string) error) (err error) {
	dir, err := AddWorktree(ctx, root, agentDir)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, RemoveWorktree(context.WithoutCancel(ctx), root, dir))
	}()
	return fn(dir)
}

func AddWorktree(ctx context.Context, root, agentDir string) (string, error) {
	if _, err := git(ctx, root, "rev-parse", "--verify", worktreeBaseName); err != nil {
		return "", fmt.Errorf("%w: %s", ErrNoGit, root)
	}
	base := filepath.Join(agentDir, worktreeDirName)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	dir := filepath.Join(base, randomName())
	if _, err := git(ctx, root, "worktree", "prune"); err != nil {
		return "", err
	}
	if _, err := git(ctx, root, "worktree", "add", "--detach", dir, worktreeBaseName); err != nil {
		return "", err
	}
	return dir, nil
}

func RemoveWorktree(parent context.Context, root, dir string) error {
	if dir == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, cleanupTimeout)
	defer cancel()
	var err error
	if _, runErr := git(ctx, root, "worktree", "remove", "--force", dir); runErr != nil {
		err = runErr
	}
	err = errors.Join(err, os.RemoveAll(dir))
	if _, pruneErr := git(ctx, root, "worktree", "prune"); pruneErr != nil {
		err = errors.Join(err, pruneErr)
	}
	return err
}

func git(ctx context.Context, dir string, args ...string) (procexec.Result, error) {
	argv := append([]string{"git"}, args...)
	result, err := procexec.Run(ctx, dir, argv, nil, worktreeTimeout, worktreeCap)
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
