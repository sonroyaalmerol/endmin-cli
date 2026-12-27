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
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
)

// Tidy forgets the edits of every project that are older than keep, with what
// only they need, and projects that are gone. 0 keeps all. For a directory
// without Git the edits are the only history there is, which keepPlain is for.
func Tidy(ctx context.Context, agentDir string, env []string, now time.Time, keep, keepPlain time.Duration) error {
	return tidy(ctx, agentDir, env, now, keep, keepPlain, repackAfter)
}

// Shrink tidies like Tidy and drops at once what that no longer needs.
func Shrink(ctx context.Context, agentDir string, env []string, now time.Time, keep time.Duration) error {
	return tidy(ctx, agentDir, env, now, keep, keep, 0)
}

// Rotatable are the snapshots of each project, for storage.Shed.
func Rotatable(agentDir string) ([]storage.Kept, error) {
	entries, err := os.ReadDir(Dir(agentDir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []storage.Kept
	for _, entry := range entries {
		dir := filepath.Join(Dir(agentDir), entry.Name())
		repo := filepath.Join(dir, filesName)
		info, err := os.Stat(filepath.Join(repo, "index"))
		if !entry.IsDir() || err != nil {
			continue
		}
		size, err := storage.DirSize(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, storage.Kept{At: info.ModTime(), Bytes: size, Remove: func() error {
			unlock, err := fileio.TryLock(repo + ".lock")
			if errors.Is(err, fileio.ErrLocked) {
				return storage.ErrInUse
			}
			if err != nil {
				return err
			}
			return errors.Join(unlock(), fileio.RemoveAll(dir))
		}})
	}
	return out, nil
}

func tidy(ctx context.Context, agentDir string, env []string, now time.Time, keep, keepPlain, repack time.Duration) error {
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
			errs = append(errs, tidyProject(ctx, filepath.Join(Dir(agentDir), entry.Name()), cleanEnv(env), now, keep, keepPlain, repack))
		}
	}
	return errors.Join(errs...)
}

func tidyProject(ctx context.Context, dir string, env []string, now time.Time, keep, keepPlain, repack time.Duration) (err error) {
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
		return (&Repo{project: project{root: dir, env: env}, dir: repo}).packGone(ctx)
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
	loose, err := r.loose()
	if err != nil {
		return err
	}
	stamp := filepath.Join(repo, packedName)
	if info, err := os.Stat(stamp); !loose && err == nil && now.Sub(info.ModTime()) < repack {
		return nil
	}
	if _, err := r.pack(ctx, nil, "repack", "--cruft", "--cruft-expiration="+expiry, "-d", "-l", "-q"); err != nil {
		// Git before 2.37 has no cruft packs and leaves such objects loose.
		if _, oldErr := r.pack(ctx, nil, "repack", "-A", "-d", "-l", "-q", "--unpack-unreachable="+expiry); oldErr != nil {
			return errors.Join(err, oldErr)
		}
	}
	_, err = r.git(ctx, nil, "prune", "--expire="+expiry)
	if err != nil {
		return fmt.Errorf("snapshots of %s: %w", user.root, err)
	}
	return os.WriteFile(stamp, nil, 0o600)
}

const (
	packedName = "packed"
	// repackAfter is how long a repository without new objects waits for
	// those that expired to be dropped from its packs.
	repackAfter = 7 * 24 * time.Hour
)

// pack runs a git command that compresses objects, on one core and with a
// small window, as it works beside the user.
func (r *Repo) pack(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return r.packer(stdin).git(ctx, append([]string{"-c", "pack.threads=1", "-c", "pack.windowMemory=64m", "-c", "pack.deltaCacheSize=32m"}, args...)...)
}

func (r *Repo) packer(stdin []byte) command {
	c := r.command(stdin)
	c.timeout, c.cli = packTimeout, git.MayUseCLI()
	return c
}

// loose says whether an object lies in a file of its own.
func (r *Repo) loose() (bool, error) {
	dirs, err := os.ReadDir(filepath.Join(r.dir, "objects"))
	if err != nil {
		return false, err
	}
	for _, dir := range dirs {
		if len(dir.Name()) != 2 {
			continue
		}
		objects, err := os.ReadDir(filepath.Join(r.dir, "objects", dir.Name()))
		if err != nil {
			return false, err
		}
		if len(objects) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// packGone packs the loose objects of a project that is not there. It lists
// them instead of following refs, which may lead into the project's own
// repository.
func (r *Repo) packGone(ctx context.Context) (err error) {
	loose, err := r.loose()
	if err != nil || !loose || !git.MayUseCLI() {
		return err
	}
	unlock, err := fileio.Lock(r.dir + ".lock")
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, unlock)
	names, err := r.packer(nil).git(ctx, "cat-file", "--batch-all-objects", "--unordered", "--batch-check=%(objectname)")
	if err != nil {
		return err
	}
	if _, err := r.pack(ctx, names, "pack-objects", "--local", "--incremental", "-q", filepath.Join(r.dir, "objects", "pack", "pack")); err != nil {
		return err
	}
	_, err = r.packer(nil).git(ctx, "prune-packed", "-q")
	return err
}
