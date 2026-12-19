package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
	rfctool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	tidyEvery = 24 * time.Hour
	// tidyDelay leaves the start of a session alone.
	tidyDelay        = 15 * time.Second
	compressLogs     = 24 * time.Hour
	compressSessions = 7 * 24 * time.Hour
	defaultKeepLogs  = 30 * 24 * time.Hour
	// defaultKeepMetrics matches the storage.keep_metrics default.
	defaultKeepMetrics = 90 * 24 * time.Hour
	tidyStamp          = "tidied"
	// unusedBatch keeps a command line within what every system takes.
	unusedBatch   = 100
	unusedTimeout = time.Minute
	// unusedGrace is for what agy still writes while it exits.
	unusedGrace = time.Minute
)

// tidier runs the housekeeping beside the sessions of a Core.
type tidier struct {
	once   sync.Once
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (t *tidier) stop() {
	if t.cancel != nil {
		t.cancel()
	}
}

// startTidying tidies the agent directory soon, and then every day; callers
// hold c.mu.
func (c *Core) startTidying(ctx context.Context) {
	c.tidier.once.Do(func() {
		ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		c.tidier.cancel = cancel
		c.tidier.wg.Go(func() {
			timer := time.NewTimer(tidyDelay)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
				if err := c.tidyWhenDue(ctx, time.Now()); err != nil && ctx.Err() == nil {
					c.opts.logger.Warn("tidy", "error", err)
				}
				timer.Reset(tidyEvery)
			}
		})
	})
}

// tidyWhenDue tidies unless this or another process did within the last day.
func (c *Core) tidyWhenDue(ctx context.Context, now time.Time) error {
	stamp := filepath.Join(c.opts.agentDir, tidyStamp)
	unlock, err := base.TryLockFile(stamp + ".lock")
	if errors.Is(err, base.ErrLocked) {
		return nil
	}
	if err != nil {
		return err
	}
	if info, err := os.Stat(stamp); err == nil && now.Sub(info.ModTime()) < tidyEvery {
		return unlock()
	}
	freed, err := c.tidy(ctx, now)
	if freed.Removed+freed.Compressed > 0 {
		c.opts.logger.Info("tidy", "removed", freed.Removed, "compressed", freed.Compressed, "bytes", freed.Bytes)
	}
	if ctx.Err() == nil {
		err = errors.Join(err, base.WriteFileAtomic(stamp, nil, 0o600))
	}
	return errors.Join(err, unlock())
}

// keepRFC is how long the text of an RFC no one reads is kept.
const keepRFC = 30 * 24 * time.Hour

func (c *Core) tidy(ctx context.Context, now time.Time) (storage.Freed, error) {
	dir := c.opts.agentDir
	keepLogs, keepHistory := defaultKeepLogs, time.Duration(0)
	if c.opts.settings != nil {
		keepLogs, keepHistory = c.settingDuration("storage.keep_logs"), c.settingDuration("storage.keep_history")
	}
	logs := func(dir, pattern string) storage.Rule {
		return storage.Rule{Dir: dir, Pattern: pattern, Compress: compressLogs, Keep: keepLogs}
	}
	freed, err := storage.Sweep(ctx, now,
		logs(worker.LogDirectory(dir), "*.log"),
		// Not compressed: a session that idles for days still reads its own.
		storage.Rule{Dir: agent.AgyLogDir(dir), Pattern: "*.log", Keep: keepLogs},
		logs(dir, "endmin-cli-*.log"),
		// Pictures are compressed already.
		storage.Rule{Dir: coding.ScreenshotDir(dir), Pattern: "*.png", Keep: keepLogs},
		storage.Rule{Dir: rfc.TextDir(rfctool.Dir(dir)), Pattern: "rfc*.txt", Keep: keepRFC},
	)
	sessions := &sessions.Store{Dir: filepath.Join(dir, "sessions")}
	tidied, sessionsErr := sessions.Tidy(ctx, now, compressSessions, keepHistory)
	freed.Add(tidied)
	runs, runsErr := tidyRuns(dir, now, keepHistory)
	freed.Removed += runs
	pruned, metricsErr := c.tidyMetrics(now)
	freed.Removed += pruned
	runsErr = errors.Join(runsErr, metricsErr)
	kept, keptErr := c.tidyKeptRuns(now, keepHistory)
	freed.Removed += kept
	runsErr = errors.Join(runsErr, keptErr)
	snapshotsErr := snapshots.Tidy(ctx, dir, c.env(), now, keepLogs, keepHistory)
	unused, unusedErr := c.removeUnusedSessions(ctx)
	freed.Removed += unused
	backupsErr := c.tidyBackups(ctx, now)
	return freed, errors.Join(err, sessionsErr, runsErr, snapshotsErr, unusedErr, backupsErr)
}

// tidyBackups keeps the backups of ops within their limits, also when no
// change was made for a while.
func (c *Core) tidyBackups(ctx context.Context, now time.Time) error {
	name := c.setting(backups.Setting)
	if name == "" {
		name = backups.DefaultRepository(c.opts.agentDir)
	}
	setting := c.setting
	if c.opts.settings == nil {
		setting = nil
	}
	done, err := backups.TidyLocal(ctx, name, backups.PolicyFrom(setting), now)
	if done.Forgotten+done.Packs+done.Repacked > 0 {
		c.opts.logger.Info("tidy backups", "result", done.String())
	}
	return err
}

func tidyRuns(agentDir string, now time.Time, keep time.Duration) (removed int, err error) {
	store, err := workflow.Open(agentDir, nil)
	if err != nil {
		return 0, err
	}
	defer base.JoinErr(&err, store.Close)
	var before time.Time
	if keep > 0 {
		before = now.Add(-keep)
	}
	return store.Tidy(before)
}

// tidyMetrics drops the metrics history older than storage.keep_metrics.
func (c *Core) tidyMetrics(now time.Time) (int, error) {
	if !c.metricsOpened {
		return 0, nil
	}
	keep := defaultKeepMetrics
	if c.opts.settings != nil {
		keep = c.settingDuration("storage.keep_metrics")
	}
	if _, err := c.metricsStore.FillMetricHistory(); err != nil {
		return 0, err
	}
	if keep <= 0 {
		return 0, nil
	}
	return c.metricsStore.PruneMetricHistory(now.Add(-keep))
}

// agy saves a conversation of 400 KB for every session, prompted or not. The
// ones never prompted are noted here as their runtime closes, and agy is asked
// to delete them at the next tidying.

func (c *Core) unusedPath() string {
	return filepath.Join(c.opts.agentDir, "agy", "unused-sessions")
}

func (c *Core) noteUnusedSessions(ids []string) {
	var lines base.TextBuffer
	for _, id := range ids {
		lines.Addf("%d %s\n", time.Now().Unix(), id)
	}
	file, err := os.OpenFile(c.unusedPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err == nil {
		_, err = file.WriteString(lines.String())
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		c.opts.logger.Debug("tidy: note unused agy sessions", "error", err)
	}
}

func (c *Core) removeUnusedSessions(ctx context.Context) (int, error) {
	path := c.unusedPath()
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return 0, err
	}
	var ids []string
	for line := range strings.Lines(base.View(data)) {
		at, id, _ := strings.Cut(strings.TrimSpace(line), " ")
		seconds, err := strconv.ParseInt(at, 10, 64)
		if err == nil && agent.AgyConversationUnchanged(c.opts.agentDir, id, time.Unix(seconds, 0).Add(unusedGrace)) {
			ids = append(ids, id)
		}
	}
	runner := c.runner()
	if runner == nil {
		runner = execrun.Runner{}
	}
	for batch := range slices.Chunk(ids, unusedBatch) {
		args := spec.AgyArgs(append([]string{"conversations", "clean", "--yes"}, batch...)...)
		result, err := runner.Run(ctx, "agy", args, adapter.RunOpts{Timeout: unusedTimeout}, nil)
		if err == nil && result.Code != 0 {
			err = fmt.Errorf("agy conversations clean: exit %d: %s", result.Code, strings.TrimSpace(result.Stderr))
		}
		if err != nil {
			return 0, err
		}
	}
	// Notes made meanwhile come after what was read.
	return len(ids), dropHead(path, len(data))
}

func dropHead(path string, read int) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return base.WriteFileAtomic(path, data[min(read, len(data)):], 0o600)
}
