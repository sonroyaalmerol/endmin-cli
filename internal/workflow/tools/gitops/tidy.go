package gitops

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

// TidyCheckouts removes the checkouts and charts that nothing used for keep.
// A checkout that holds anything its remote does not have stays.
func TidyCheckouts(ctx context.Context, root string, env []string, now time.Time, keep time.Duration) (int, error) {
	if keep <= 0 {
		return 0, nil
	}
	before := now.Add(-keep)
	removed := 0
	var errs []error
	drop := func(path string) {
		if err := fileio.RemoveAll(path); err != nil {
			errs = append(errs, err)
			return
		}
		removed++
	}
	charts, err := filepath.Glob(filepath.Join(chartDir(root), "*", "*"))
	errs = append(errs, err)
	for _, chart := range charts {
		if info, err := os.Lstat(chart); err == nil && info.ModTime().Before(before) {
			drop(chart)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for _, entry := range entries {
		dir := filepath.Join(root, entry.Name())
		if entry.IsDir() && nameRe.MatchString(entry.Name()) && idle(dir, before) && published(ctx, dir, env) {
			drop(dir)
		}
	}
	return removed, errors.Join(errs...)
}

// idle says whether Git did nothing in the checkout since before.
func idle(dir string, before time.Time) bool {
	seen := false
	for _, name := range []string{"HEAD", "FETCH_HEAD", "index"} {
		info, err := os.Stat(filepath.Join(dir, ".git", name))
		if err != nil {
			continue
		}
		if !info.ModTime().Before(before) {
			return false
		}
		seen = true
	}
	return seen
}

// published says whether the remote has everything the checkout holds.
func published(ctx context.Context, dir string, env []string) bool {
	repo := git.Open(dir, git.WithEnv(env))
	entries, err := repo.Status(ctx)
	if err != nil || len(entries) > 0 {
		return false
	}
	gitDir := filepath.Join(dir, ".git")
	packed, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if _, err := os.Stat(filepath.Join(gitDir, "refs", "stash")); err == nil || strings.Contains(string(packed), "refs/stash") {
		return false
	}
	revs := map[string]bool{"HEAD": true}
	for line := range strings.Lines(string(packed)) {
		if _, ref, ok := strings.Cut(strings.TrimSpace(line), " "); ok && strings.HasPrefix(ref, "refs/heads/") {
			revs[ref] = true
		}
	}
	heads := filepath.Join(gitDir, "refs", "heads")
	err = filepath.WalkDir(heads, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(heads, path)
		revs["refs/heads/"+filepath.ToSlash(name)] = true
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	for rev := range revs {
		if on, err := repo.OnRemote(ctx, rev); err != nil || len(on) == 0 {
			return false
		}
	}
	return true
}
