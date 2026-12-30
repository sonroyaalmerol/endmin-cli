package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	engineDirName = "storage"
	stateDBName   = "state.db"
)

type Engine struct {
	DB        *tier1.DB
	Artifacts *artifact.Store
}

// OpenState opens the database of an agent directory, and first brings a
// store of an older version up to date.
func OpenState(ctx context.Context, agentDir string) (*tier1.DB, error) {
	db, err := tier1.OpenSQLite(ctx, StatePath(agentDir), 0)
	if err != nil {
		return nil, err
	}
	if err := absorbSegments(ctx, db); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func OpenEngine(ctx context.Context, agentDir string) (*Engine, error) {
	return newEngine(OpenState(ctx, agentDir))
}

func OpenEngineReadOnly(ctx context.Context, agentDir string) (*Engine, error) {
	return newEngine(tier1.OpenSQLiteReadOnly(ctx, StatePath(agentDir)))
}

func newEngine(db *tier1.DB, err error) (*Engine, error) {
	if err != nil {
		return nil, err
	}
	return &Engine{DB: db, Artifacts: artifact.New(db)}, nil
}

func Exists(agentDir string) (bool, error) {
	_, err := os.Stat(StatePath(agentDir))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func StatePath(agentDir string) string {
	return filepath.Join(agentDir, engineDirName, stateDBName)
}

func (e *Engine) Close() error {
	return e.DB.Close()
}
