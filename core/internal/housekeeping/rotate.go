package housekeeping

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

// recent is what rotation never takes.
const recent = 24 * time.Hour

// rotate removes the oldest history while all of it holds more than
// storage.max_mb. Backups and metrics have limits of their own.
func rotate(ctx context.Context, cfg Config, now time.Time, saved *sessions.Store, keepLogs time.Duration) (storage.Freed, error) {
	limit := int64(defaultMaxMB)
	if cfg.Setting != nil {
		if mb, err := strconv.ParseInt(cfg.Setting("storage.max_mb"), 10, 32); err == nil {
			limit = mb
		}
	}
	if limit <= 0 {
		return storage.Freed{}, nil
	}
	limit <<= 20
	items, err := rotatable(cfg, saved)
	freed, held, shedErr := storage.Shed(items, limit, now.Add(-recent))
	err = errors.Join(err, shedErr)
	if keepLogs <= 0 {
		keepLogs = defaultKeepHistory
	}
	// What is left was used today, so only its own past can go.
	for keep := keepLogs / 2; held > limit && keep >= recent && ctx.Err() == nil; keep /= 2 {
		err = errors.Join(err, snapshots.Shrink(ctx, cfg.AgentDir, cfg.Env(), now, keep))
		rest, listErr := rotatable(cfg, saved)
		err = errors.Join(err, listErr)
		var left int64
		for _, item := range rest {
			left += item.Bytes
		}
		freed.Bytes += max(held-left, 0)
		held = left
	}
	return freed, err
}

func rotatable(cfg Config, saved *sessions.Store) ([]storage.Kept, error) {
	dir := cfg.AgentDir
	items, err := saved.Rotatable()
	add := func(more []storage.Kept, moreErr error) {
		items, err = append(items, more...), errors.Join(err, moreErr)
	}
	add(snapshots.Rotatable(dir))
	if cfg.Runs != nil {
		add(cfg.Runs())
	}
	for _, logs := range []string{worker.LogDirectory(dir), agent.AgyLogDir(dir), coding.ScreenshotDir(dir)} {
		add(files(logs))
	}
	return items, err
}

func files(dir string) ([]storage.Kept, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []storage.Kept
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		out = append(out, storage.Kept{At: info.ModTime(), Bytes: info.Size(), Remove: func() error {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		}})
	}
	return out, nil
}
