package workflow

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/packed"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	metricKind   = 1
	metricStream = "metrics:"

	metricStreams = `stream >= 'metrics:' AND stream < 'metrics;'`
	insertMetric  = `INSERT INTO stream_index (stream, seq, segment_id, offset, length, kind, at, payload)
		VALUES (?1, (SELECT COALESCE(MAX(seq), 0) + 1 FROM stream_index WHERE stream = ?1), 0, 0, ?2, ?3, ?4, ?5)`
	runMetrics   = `SELECT payload FROM stream_index WHERE stream = ? ORDER BY seq`
	sinceMetrics = `SELECT payload FROM stream_index INDEXED BY stream_index_metrics WHERE ` + metricStreams + ` AND at >= ? ORDER BY at, rowid`
	pruneMetrics = `DELETE FROM stream_index INDEXED BY stream_index_metrics WHERE ` + metricStreams + ` AND at < ?`
)

// AppendMetric records one metrics envelope, for its run when it has one. It
// is kept until storage.keep_metrics drops it, even when the run is removed.
func (s Store) AppendMetric(runID string, record metrics.Envelope) error {
	if runID != "" && !ValidRunID(runID) {
		return fmt.Errorf("invalid run id %q", runID)
	}
	if err := s.writable(); err != nil {
		return err
	}
	if record.Timestamp.IsZero() {
		record.Timestamp = time.Now()
	}
	if runID != "" {
		record.Scope.RunID = runID
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	line, err := packed.Pack(data)
	if err != nil {
		return fmt.Errorf("workflow: a metric: %w", err)
	}
	return s.handle.engine.DB.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(tier1.RootContext{}, insertMetric, metricStream+record.Scope.RunID, len(line), metricKind, record.Timestamp.UnixNano(), line)
		return err
	})
}

func (s Store) readMetrics(query string, arg any) (out []metrics.Envelope, err error) {
	err = s.handle.engine.DB.View(tier1.RootContext{}, func(tx *sql.Tx) error {
		return packed.Each(tier1.RootContext{}, tx, func(line []byte, err error) error {
			var envelope metrics.Envelope
			if err == nil && json.Unmarshal(line, &envelope) == nil {
				out = append(out, envelope)
			}
			return nil
		}, query, arg)
	})
	return out, err
}

// ReadMetricHistory returns every envelope of every project recorded at or
// after since, oldest first; a zero since reads them all.
func (s Store) ReadMetricHistory(since time.Time) ([]metrics.Envelope, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	from := int64(math.MinInt64)
	if !since.IsZero() {
		from = since.UnixNano()
	}
	return s.readMetrics(sinceMetrics, from)
}

func (s Store) PruneMetricHistory(before time.Time) (removed int, err error) {
	if err := s.writable(); err != nil {
		return 0, err
	}
	err = s.handle.engine.DB.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(tier1.RootContext{}, pruneMetrics, before.UnixNano())
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		removed = int(count)
		return err
	})
	return removed, err
}

// ReadMetrics returns the metrics envelopes of a run that was not removed, in
// the order they were stored, including those of a metrics.jsonl kept by an
// older version.
func (s Store) ReadMetrics(runID string) ([]metrics.Envelope, error) {
	if !ValidRunID(runID) {
		return nil, fmt.Errorf("invalid run id %q", runID)
	}
	if _, err := s.Stat(s.RunDir(runID)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []metrics.Envelope
	data, err := s.ReadFile(filepath.Join(s.RunDir(runID), "metrics.jsonl"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for line := range bytes.Lines(data) {
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		var envelope metrics.Envelope
		if err := json.Unmarshal(line, &envelope); err != nil {
			return nil, err
		}
		out = append(out, envelope)
	}
	logged, err := s.readMetrics(runMetrics, metricStream+runID)
	return append(out, logged...), err
}
