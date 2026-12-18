package snapshots

import (
	"context"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Mark records the files as they are now and returns the snapshot, for Since
// to compare with later.
func (r *Repo) Mark(ctx context.Context) (mark string, err error) {
	unlock, err := r.lock()
	if err != nil {
		return "", err
	}
	defer base.JoinErr(&err, unlock)
	now, err := r.take(ctx)
	if err != nil {
		return "", err
	}
	return now.tree, r.others(now)
}

// Since is what changed after Mark returned mark: new files, files that
// changed and files that are gone, untracked ones included.
func (r *Repo) Since(ctx context.Context, mark string) (changes []Change, err error) {
	unlock, err := r.lock()
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, unlock)
	now, err := r.take(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.others(now); err != nil {
		return nil, err
	}
	return r.changes(ctx, mark, now.tree)
}
