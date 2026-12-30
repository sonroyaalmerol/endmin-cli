// Package sweep keeps the agent directory within its limits: it
// compresses and removes old logs, sessions, runs, metrics and backups.
package sweep

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/gitops"
	rfctool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	tidyEvery = 24 * time.Hour
	// tidyDelay leaves the start of a session alone.
	tidyDelay        = 15 * time.Second
	compressLogs     = 24 * time.Hour
	compressSessions = 7 * 24 * time.Hour
	defaultKeepLogs  = 30 * 24 * time.Hour
	// These match the storage.keep_history and storage.max_mb defaults.
	defaultKeepHistory = 90 * 24 * time.Hour
	defaultMaxMB       = 2048
	// defaultKeepMetrics matches the storage.keep_metrics default.
	defaultKeepMetrics = 90 * 24 * time.Hour
	tidyStamp          = "tidied"
	// unusedBatch keeps a command line within what every system takes.
	unusedBatch   = 100
	unusedTimeout = time.Minute
	// unusedGrace is for what agy still writes while it exits.
	unusedGrace = time.Minute
)

// Config is what tidying reads, each when it is needed.
type Config struct {
	AgentDir string
	Logger   *slog.Logger
	// Setting and Duration read the settings; both are nil without any.
	Setting  func(key string) string
	Duration func(key string) time.Duration
	Env      func() []string
	Runner   func() adapter.Runner
	// Metrics is the metrics history, or nil while none is open.
	Metrics func() Metrics
	// KeptRuns removes the kept runs older than keep.
	KeptRuns func(now time.Time, keep time.Duration) (int, error)
	// Runs are the kept runs that may go when room is needed.
	Runs func() ([]storage.Kept, error)
	// Temp clears the temporary directory of this process, or is nil.
	Temp func(now time.Time) error
}

type Metrics interface {
	PruneMetricHistory(before time.Time) (int, error)
}

// Tidier runs the sweep beside the sessions of a Core.
type Tidier struct {
	once   sync.Once
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (t *Tidier) Stop() {
	if t.cancel != nil {
		t.cancel()
	}
}

func (t *Tidier) Wait() { t.wg.Wait() }

// Start tidies the agent directory soon, and then every day.
func (t *Tidier) Start(ctx context.Context, cfg Config) {
	t.once.Do(func() {
		ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		t.cancel = cancel
		t.wg.Go(func() {
			timer := time.NewTimer(tidyDelay)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
				if cfg.Temp != nil {
					if err := cfg.Temp(time.Now()); err != nil {
						cfg.Logger.Warn("tidy the temporary directory", "error", err)
					}
				}
				if err := WhenDue(ctx, cfg, time.Now()); err != nil && ctx.Err() == nil {
					cfg.Logger.Warn("tidy", "error", err)
				}
				timer.Reset(tidyEvery)
			}
		})
	})
}

// WhenDue tidies unless this or another process did within the last day.
func WhenDue(ctx context.Context, cfg Config, now time.Time) error {
	stamp := filepath.Join(cfg.AgentDir, tidyStamp)
	unlock, err := fileio.TryLock(stamp + ".lock")
	if errors.Is(err, fileio.ErrLocked) {
		return nil
	}
	if err != nil {
		return err
	}
	if info, err := os.Stat(stamp); err == nil && now.Sub(info.ModTime()) < tidyEvery {
		return unlock()
	}
	freed, err := Tidy(ctx, cfg, now)
	// It reads far more than a daemon at rest, which would keep that memory.
	debug.FreeOSMemory()
	if freed.Removed+freed.Compressed > 0 {
		cfg.Logger.Info("tidy", "removed", freed.Removed, "compressed", freed.Compressed, "bytes", freed.Bytes)
	}
	if ctx.Err() == nil {
		err = errors.Join(err, fileio.WriteAtomic(stamp, nil, 0o600))
	}
	return errors.Join(err, unlock())
}

// keepRFC is how long the text of an RFC no one reads is kept.
const keepRFC = 30 * 24 * time.Hour

// Tidy compresses and removes what the agent directory no longer needs.
func Tidy(ctx context.Context, cfg Config, now time.Time) (storage.Freed, error) {
	dir := cfg.AgentDir
	keepLogs, keepHistory := defaultKeepLogs, defaultKeepHistory
	if cfg.Duration != nil {
		keepLogs, keepHistory = cfg.Duration("storage.keep_logs"), cfg.Duration("storage.keep_history")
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
		storage.Rule{Dir: filepath.Join(dir, "ops-logs"), Pattern: "*.jsonl", Keep: keepHistory},
		storage.Rule{Dir: filepath.Join(dir, "tmp", "spill"), Pattern: "*.txt", Keep: spill.KeepFor},
		storage.Rule{Dir: rfc.TextDir(rfctool.Dir(dir)), Pattern: "rfc*.txt", Keep: keepRFC},
	)
	sessions := &sessions.Store{Dir: filepath.Join(dir, "sessions")}
	tidied, sessionsErr := sessions.Tidy(ctx, now, compressSessions, keepHistory)
	freed.Add(tidied)
	runs, runsErr := tidyRuns(dir, now, keepHistory)
	freed.Removed += runs
	pruned, metricsErr := tidyMetrics(cfg, now)
	freed.Removed += pruned
	runsErr = errors.Join(runsErr, metricsErr)
	if cfg.KeptRuns != nil {
		kept, keptErr := cfg.KeptRuns(now, keepHistory)
		freed.Removed += kept
		runsErr = errors.Join(runsErr, keptErr)
	}
	snapshotsErr := snapshots.Tidy(ctx, dir, cfg.Env(), now, keepLogs, keepHistory)
	unused, unusedErr := removeUnusedSessions(ctx, cfg)
	freed.Removed += unused
	old, oldErr := removeOldSessions(ctx, cfg, now, keepLogs)
	freed.Removed += old
	staged, stagedErr := removeStaging(dir, now.Add(-stagingGrace))
	freed.Removed += staged
	backupsErr := tidyBackups(ctx, cfg, now)
	checkouts, checkoutsErr := gitops.TidyCheckouts(ctx, ops.CheckoutRoot(dir), cfg.Env(), now, keepHistory)
	freed.Removed += checkouts
	shed, shedErr := rotate(ctx, cfg, now, sessions, keepLogs)
	freed.Add(shed)
	compacted, compactErr := compactState(ctx, dir)
	freed.Bytes += compacted
	return freed, errors.Join(compactErr, checkoutsErr, shedErr, err, sessionsErr, runsErr, snapshotsErr, unusedErr, oldErr, stagedErr, backupsErr)
}

// compactState comes last, as what the rest removed leaves free pages.
func compactState(ctx context.Context, agentDir string) (freed int64, err error) {
	if there, err := storage.Exists(agentDir); err != nil || !there {
		return 0, err
	}
	db, err := storage.OpenState(ctx, agentDir)
	if err != nil {
		return 0, err
	}
	defer base.JoinErr(&err, db.Close)
	return db.Compact(ctx)
}

// tidyBackups keeps the backups of ops within their limits, also when no
// change was made for a while.
func tidyBackups(ctx context.Context, cfg Config, now time.Time) error {
	name := ""
	if cfg.Setting != nil {
		name = cfg.Setting(backups.Setting)
	}
	if name == "" {
		name = backups.DefaultRepository(cfg.AgentDir)
	}
	done, err := backups.TidyLocal(ctx, name, backups.PolicyFrom(cfg.Setting), now)
	if done.Forgotten+done.Packs+done.Repacked > 0 {
		cfg.Logger.Info("tidy backups", "result", done.String())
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

func tidyMetrics(cfg Config, now time.Time) (int, error) {
	var metrics Metrics
	if cfg.Metrics != nil {
		metrics = cfg.Metrics()
	}
	if metrics == nil {
		return 0, nil
	}
	keep := defaultKeepMetrics
	if cfg.Duration != nil {
		keep = cfg.Duration("storage.keep_metrics")
	}
	if keep <= 0 {
		return 0, nil
	}
	return metrics.PruneMetricHistory(now.Add(-keep))
}

// agy saves a conversation of 400 KB for every session, prompted or not. The
// ones never prompted are noted here as their runtime closes, and agy is asked
// to delete them at the next tidying.

func UnusedPath(agentDir string) string {
	return filepath.Join(agentDir, "agy", "unused-sessions")
}

// NoteUnused notes agy sessions that were never prompted, for the next tidying
// to delete.
func NoteUnused(agentDir string, logger *slog.Logger, ids []string) {
	noteSessions(UnusedPath(agentDir), logger, ids...)
}

// resumedMark goes before a session that is no longer unused. Adding a line
// loses none that another process adds.
const resumedMark = "+"

// NoteResumed keeps a session noted as unused, which a run opens again.
func NoteResumed(agentDir string, logger *slog.Logger, id string) {
	noteSessions(UnusedPath(agentDir), logger, resumedMark+id)
}

func noteSessions(path string, logger *slog.Logger, ids ...string) {
	var lines base.TextBuffer
	for _, id := range ids {
		lines.Addf("%d %s\n", time.Now().Unix(), id)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err == nil {
		_, err = file.WriteString(lines.String())
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		logger.Debug("tidy: note agy sessions", "error", err)
	}
}

func removeUnusedSessions(ctx context.Context, cfg Config) (int, error) {
	path := UnusedPath(cfg.AgentDir)
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return 0, err
	}
	var ids []string
	for line := range strings.Lines(borrow.View(data)) {
		at, id, _ := strings.Cut(strings.TrimSpace(line), " ")
		if id, resumed := strings.CutPrefix(id, resumedMark); resumed {
			ids = slices.DeleteFunc(ids, func(noted string) bool { return noted == id })
			continue
		}
		seconds, err := strconv.ParseInt(at, 10, 64)
		if err == nil && agent.AgyConversationUnchanged(cfg.AgentDir, id, time.Unix(seconds, 0).Add(unusedGrace)) {
			ids = append(ids, id)
		}
	}
	if err := cleanConversations(ctx, cfg, ids); err != nil {
		return 0, err
	}
	// Notes made meanwhile come after what was read.
	return len(ids), dropHead(path, len(data))
}

func cleanConversations(ctx context.Context, cfg Config, ids []string) error {
	var runner adapter.Runner
	if cfg.Runner != nil {
		runner = cfg.Runner()
	}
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
			return err
		}
	}
	return nil
}

func dropHead(path string, read int) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return fileio.WriteAtomic(path, data[min(read, len(data)):], 0o600)
}
