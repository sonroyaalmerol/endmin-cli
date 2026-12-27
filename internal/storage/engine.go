package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	engineDirName = "storage"
	stateDBName   = "state.db"

	metricsDirName     = "metrics"
	metricSegmentBytes = 4 << 20

	streamsDirName     = "streams"
	streamSegmentBytes = 4 << 20
)

type Engine struct {
	DB        *tier1.DB
	Log       *segment.Log
	Artifacts *artifact.Store
	Cold      *cold.Exporter
}

func OpenEngine(ctx context.Context, agentDir string) (*Engine, error) {
	dir := filepath.Join(agentDir, engineDirName)
	db, err := tier1.OpenSQLite(ctx, filepath.Join(dir, stateDBName), 0)
	if err != nil {
		return nil, err
	}
	log, err := artifact.Recover(ctx, db, dir)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return newEngine(db, log, dir), nil
}

func OpenEngineReadOnly(ctx context.Context, agentDir string) (*Engine, error) {
	dir := filepath.Join(agentDir, engineDirName)
	db, err := tier1.OpenSQLiteReadOnly(ctx, filepath.Join(dir, stateDBName))
	if err != nil {
		return nil, err
	}
	log, err := segment.Open(dir, segment.Options{ReadOnly: true})
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return newEngine(db, log, dir), nil
}

func newEngine(db *tier1.DB, log *segment.Log, dir string) *Engine {
	exporter := cold.NewExporter(db, log, dir, map[byte]string{artifact.RecordKind: "artifact"})
	return &Engine{DB: db, Log: log, Artifacts: artifact.New(db, log, exporter), Cold: exporter}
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

func OpenStreamLog(agentDir string) (*segment.Log, error) {
	return segment.Open(filepath.Join(agentDir, engineDirName, streamsDirName), segment.Options{SegmentBytes: streamSegmentBytes})
}

func OpenStreamLogReadOnly(agentDir string) (*segment.Log, error) {
	return segment.Open(filepath.Join(agentDir, engineDirName, streamsDirName), segment.Options{ReadOnly: true})
}

func OpenMetricLog(agentDir string) (*segment.Log, error) {
	return openMetricLog(agentDir, segment.Options{SegmentBytes: metricSegmentBytes})
}

func OpenMetricLogReadOnly(agentDir string) (*segment.Log, error) {
	return openMetricLog(agentDir, segment.Options{ReadOnly: true})
}

func openMetricLog(agentDir string, options segment.Options) (*segment.Log, error) {
	return segment.Open(filepath.Join(agentDir, engineDirName, metricsDirName), options)
}

func (e *Engine) Close() error {
	return errors.Join(e.Log.Close(), e.DB.Close())
}
