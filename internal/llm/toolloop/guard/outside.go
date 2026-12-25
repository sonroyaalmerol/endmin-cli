package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

type Access int

const (
	ReadAccess Access = iota
	WriteAccess
	MountReadAccess
	MountWriteAccess
)

type Outside func(ctx context.Context, path string, access Access) error

var (
	ErrOutsideRefused = errors.New("[outside] access refused")
	ErrOutsideDenied  = errors.New("[outside] access denied")
)

const (
	outsideYes      = "Allow"
	outsideNo       = "Don't allow"
	outsideQuestion = "Allow %s access to the folder %s, which is outside the project?"
	outsideRefusal  = "%s is not opened from outside the project: it holds secrets, system state or the agent's own files. Do not try it another way."
	outsideDenied   = "the user did not allow %s access to the folder %s, or no one could be asked. Do not try it another way; ask them what they want instead."
	outsideSafer    = "the user did not allow %s access to the folder %s:\n%s"
)

type access struct {
	name  string
	level risk.Level
	note  string
}

const mountNote = " A script reaches every file in it, secrets included."

var accessKinds = map[Access]access{
	ReadAccess:       {name: "read", level: risk.Medium},
	WriteAccess:      {name: "write", level: risk.High},
	MountReadAccess:  {name: "read", level: risk.High, note: mountNote},
	MountWriteAccess: {name: "write", level: risk.High, note: mountNote},
}

type folderGrant struct {
	folder string
	access access
}

type pendingAsk struct {
	done chan struct{}
	err  error
}

func AskOutside(ui Asker, agentDir string) Outside {
	var mu sync.Mutex
	granted := map[folderGrant]bool{}
	pending := map[folderGrant]*pendingAsk{}
	return func(ctx context.Context, path string, mode Access) error {
		if agentDir != "" && fspath.Within(agentDir, path) || !fspath.OutsideReadable(path) {
			return fmt.Errorf("%w: "+outsideRefusal, ErrOutsideRefused, path)
		}
		kind := accessKinds[mode]
		key := folderGrant{folder: folderOf(path), access: kind}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			mu.Lock()
			if granted[key] {
				mu.Unlock()
				return nil
			}
			waiting, ok := pending[key]
			if !ok {
				break
			}
			mu.Unlock()
			select {
			case <-waiting.done:
				if waiting.err != nil && !isContextError(waiting.err) {
					return waiting.err
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		asked := &pendingAsk{done: make(chan struct{})}
		pending[key] = asked
		mu.Unlock()
		asked.err = askFolder(ctx, ui, kind, key.folder)
		mu.Lock()
		if asked.err == nil {
			granted[key] = true
		}
		delete(pending, key)
		mu.Unlock()
		close(asked.done)
		return asked.err
	}
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func askFolder(ctx context.Context, ui Asker, kind access, folder string) error {
	verdict := risk.Ask(ctx, ui, kind.level, fmt.Sprintf(outsideQuestion, kind.name, folder)+kind.note, outsideYes, outsideNo)
	if err := ctx.Err(); err != nil {
		return err
	}
	switch verdict {
	case risk.Approved:
		return nil
	case risk.SaferWanted:
		return fmt.Errorf("%w: "+outsideSafer, ErrOutsideDenied, kind.name, folder, risk.SaferWay)
	}
	return fmt.Errorf("%w: "+outsideDenied, ErrOutsideDenied, kind.name, folder)
}

func folderOf(path string) string {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return path
	}
	return filepath.Dir(path)
}
