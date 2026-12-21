package housekeeping

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
)

// stagingGrace is far more than any write takes.
const stagingGrace = 24 * time.Hour

// staging matches what an interrupted write leaves beside its target.
var staging = regexp.MustCompile(`^\..+\.[0-9]+\.tmp$|^\.(new|keep)-[0-9]+(\.old)?$`)

// elsewhere are directories whose contents are not written by the harness, or
// that clean up after themselves.
var elsewhere = map[string]bool{"backups": true, "ops-checkouts": true, "workflow-worktrees": true, "playwright": true, "skills": true}

// removeStaging removes the unfinished files of processes that were stopped
// while they wrote.
func removeStaging(agentDir string, before time.Time) (int, error) {
	removed := 0
	var errs []error
	err := filepath.WalkDir(agentDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			return nil
		}
		if staging.MatchString(entry.Name()) {
			info, err := entry.Info()
			if err == nil && info.ModTime().Before(before) {
				errs = append(errs, fileio.RemoveAll(path))
				removed++
			}
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() && (elsewhere[entry.Name()] || path == snapshots.Dir(agentDir)) {
			return fs.SkipDir
		}
		return nil
	})
	return removed, errors.Join(append(errs, err)...)
}

// SessionsPath lists the agy sessions made here: agy keeps every one, and
// those of the user's own agy are not for the harness to delete.
func SessionsPath(agentDir string) string {
	return filepath.Join(agentDir, "agy", "sessions")
}

func NoteSession(agentDir string, logger *slog.Logger, id string) {
	noteSessions(SessionsPath(agentDir), logger, id)
}

// removeOldSessions has agy delete the sessions made here that nothing was
// written to for keep. The transcript of a run is kept apart from them.
func removeOldSessions(ctx context.Context, cfg Config, now time.Time, keep time.Duration) (int, error) {
	if keep <= 0 {
		return 0, nil
	}
	path := SessionsPath(cfg.AgentDir)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return 0, err
	}
	var ids []string
	var kept base.TextBuffer
	for line := range strings.Lines(borrow.View(data)) {
		at, id, _ := strings.Cut(strings.TrimSpace(line), " ")
		seconds, err := strconv.ParseInt(at, 10, 64)
		switch {
		case err != nil, now.Sub(time.Unix(seconds, 0)) > stagingGrace && agent.AgyConversationGone(cfg.AgentDir, id):
		case agent.AgyConversationUnchanged(cfg.AgentDir, id, now.Add(-keep)):
			ids = append(ids, id)
		default:
			kept.Addf("%s %s\n", at, id)
		}
	}
	if err := cleanConversations(ctx, cfg, ids); err != nil {
		return 0, err
	}
	// Notes made meanwhile come after what was read.
	latest, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return len(ids), fileio.WriteAtomic(path, append([]byte(kept.String()), latest[min(len(data), len(latest)):]...), 0o600)
}
