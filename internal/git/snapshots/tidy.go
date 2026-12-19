package snapshots

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

// Tidy forgets the edits of every project that are older than keep, with what
// only they need, and projects that are gone. 0 keeps all. For a directory
// without Git the edits are the only history there is, which keepPlain is for.
func Tidy(ctx context.Context, agentDir string, env []string, now time.Time, keep, keepPlain time.Duration) error {
	if keep <= 0 {
		return nil
	}
	entries, err := os.ReadDir(Dir(agentDir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if entry.IsDir() {
			errs = append(errs, tidyProject(ctx, filepath.Join(Dir(agentDir), entry.Name()), cleanEnv(env), now, keep, keepPlain))
		}
	}
	return errors.Join(errs...)
}

func tidyProject(ctx context.Context, dir string, env []string, now time.Time, keep, keepPlain time.Duration) (err error) {
	before := now.Add(-keep)
	repo := filepath.Join(dir, filesName)
	root, err := os.ReadFile(filepath.Join(repo, "ready"))
	if err != nil {
		// Only the HEAD repository, which has nothing of its own, or nothing.
		return nil
	}
	info, err := os.Stat(filepath.Join(repo, "index"))
	if err != nil {
		return nil
	}
	user := project{root: strings.TrimRight(string(root), "\r\n"), env: env}
	if _, err := os.Stat(user.root); errors.Is(err, fs.ErrNotExist) {
		if info.ModTime().Before(before) {
			return os.RemoveAll(dir)
		}
		return nil
	}
	unlock, err := fileio.Lock(repo + ".lock")
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, unlock)
	r := &Repo{project: user, dir: repo}
	if _, err := os.Stat(filepath.Join(user.root, ".git")); errors.Is(err, fs.ErrNotExist) {
		if keepPlain <= 0 {
			return nil
		}
		before = now.Add(-max(keep, keepPlain))
	}
	var refs base.TextBuffer
	for _, prefix := range []string{editsRef, undoneRef} {
		edits, err := r.list(ctx, prefix)
		if err != nil {
			return err
		}
		for _, edit := range edits {
			if edit.At.Before(before) {
				refs.Addf("delete %s\n", edit.ref)
			}
		}
	}
	if expired := refs.String(); expired != "" {
		if _, err := r.git(ctx, []byte(expired), "update-ref", "--stdin"); err != nil {
			return err
		}
	}
	expiry := before.UTC().Format("2006-01-02T15:04:05Z")
	// Snapshots without an edit, such as that of a turn under way, are safe
	// for as long as edits are.
	if _, err := r.git(ctx, nil, "repack", "-A", "-d", "-l", "-q", "--unpack-unreachable="+expiry); err != nil {
		return err
	}
	_, err = r.git(ctx, nil, "prune", "--expire="+expiry)
	if err != nil {
		return fmt.Errorf("snapshots of %s: %w", user.root, err)
	}
	return nil
}
