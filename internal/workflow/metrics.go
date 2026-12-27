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
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
	"github.com/valyala/fastjson"
)

const (
	metricsDir        = "metrics"
	metricKind   byte = 1
	metricBatch       = 512
	metricStream      = "metrics:"

	metricStreams = `stream >= 'metrics:' AND stream < 'metrics;'`
	appendTail    = `INSERT INTO metric_tail (stream, at, line) VALUES (?, ?, ?)`
	oldestTail    = `SELECT rowid, stream, at, line FROM metric_tail ORDER BY rowid LIMIT ?`
	tailSpan      = `SELECT ? - MIN(rowid) + 1 FROM metric_tail`
	dropTail      = `DELETE FROM metric_tail WHERE rowid <= ?`
	countTail     = `SELECT COUNT(*) FROM metric_tail`
	insertMetric  = `INSERT INTO stream_index (stream, seq, segment_id, offset, length, kind, at)
		VALUES (?1, (SELECT COALESCE(MAX(seq), 0) + 1 FROM stream_index WHERE stream = ?1), ?2, ?3, ?4, ?5, ?6)`
	countMetrics = `SELECT (SELECT COUNT(*) FROM stream_index WHERE ` + metricStreams + `) + (SELECT COUNT(*) FROM metric_tail)`
	runMetrics   = `SELECT segment_id, offset, length, NULL, seq, 0 AS pending, rowid AS n FROM stream_index WHERE stream = ?1
		UNION ALL SELECT 0, 0, 0, line, 0, 1, rowid FROM metric_tail WHERE stream = ?1 ORDER BY 6, 5, 7`
	sinceMetrics = `SELECT segment_id, offset, length, NULL, at, 0 AS pending, rowid AS n FROM stream_index WHERE ` + metricStreams + ` AND at >= ?1
		UNION ALL SELECT 0, 0, 0, line, at, 1, rowid FROM metric_tail WHERE at >= ?1 ORDER BY 5, 6, 7`
	pruneIndexed = `DELETE FROM stream_index WHERE ` + metricStreams + ` AND at < ?`
	pruneTail    = `DELETE FROM metric_tail WHERE at < ?`
	lockIndex    = `UPDATE stream_index SET seq = seq WHERE 0`
	liveSegments = `SELECT DISTINCT segment_id FROM stream_index WHERE ` + metricStreams
)

var metricParsers fastjson.ParserPool

func metricKey(line []byte) (string, time.Time) {
	parser := metricParsers.Get()
	defer metricParsers.Put(parser)
	record, err := parser.ParseBytes(line)
	if err != nil {
		return "", time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, string(record.GetStringBytes("ts")))
	if err != nil {
		return "", time.Time{}
	}
	return string(record.GetStringBytes("scope", "runId")), at
}

func queueMetric(tx *sql.Tx, runID string, at time.Time, line []byte) (int64, error) {
	if len(line) > segment.MaxPayloadBytes {
		return 0, fmt.Errorf("%w: a metric of %d bytes", segment.ErrPayloadTooLarge, len(line))
	}
	var nanos int64
	if !at.IsZero() {
		nanos = at.UnixNano()
	}
	result, err := tx.ExecContext(tier1.RootContext{}, appendTail, metricStream+runID, nanos, line)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

type tailMetric struct {
	id     int64
	stream string
	at     int64
	line   []byte
}

func oldestMetrics(tx *sql.Tx) (out []tailMetric, err error) {
	rows, err := tx.QueryContext(tier1.RootContext{}, oldestTail, metricBatch)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var metric tailMetric
		if err := rows.Scan(&metric.id, &metric.stream, &metric.at, &metric.line); err != nil {
			return nil, err
		}
		out = append(out, metric)
	}
	return out, rows.Err()
}

func batchQueued(tx *sql.Tx) (bool, error) {
	var queued int
	err := tx.QueryRowContext(tier1.RootContext{}, countTail).Scan(&queued)
	return queued >= metricBatch, err
}

func compactMetrics(tx *sql.Tx, log *segment.Log) error {
	if _, err := tx.ExecContext(tier1.RootContext{}, lockIndex); err != nil {
		return err
	}
	full, err := batchQueued(tx)
	if err != nil || !full {
		return err
	}
	pending, err := oldestMetrics(tx)
	if err != nil {
		return err
	}
	locations := make([]segment.Location, len(pending))
	if _, err := log.Write(func(batch *segment.Batch) (err error) {
		for i, metric := range pending {
			if locations[i], err = batch.Append(metricKind, 0, metric.line); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for i, metric := range pending {
		at := locations[i]
		if _, err := tx.ExecContext(tier1.RootContext{}, insertMetric, metric.stream, at.Segment, at.Offset, at.Length, metricKind, metric.at); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(tier1.RootContext{}, dropTail, pending[len(pending)-1].id)
	return err
}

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
	full := false
	err = s.handle.engine.DB.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		full = false
		queued, err := queueMetric(tx, record.Scope.RunID, record.Timestamp, data)
		if err != nil {
			return err
		}
		var span int64
		if err := tx.QueryRowContext(tier1.RootContext{}, tailSpan, queued).Scan(&span); err != nil || span < metricBatch {
			return err
		}
		full, err = batchQueued(tx)
		return err
	})
	if err != nil || !full {
		return err
	}
	return s.handle.engine.DB.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		return compactMetrics(tx, s.handle.metrics)
	})
}

type storedMetric struct {
	at     segment.Location
	line   []byte
	queued bool
}

func storedMetrics(tx *sql.Tx, query string, arg any) (out []storedMetric, err error) {
	rows, err := tx.QueryContext(tier1.RootContext{}, query, arg)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var metric storedMetric
		var order, n int64
		if err := rows.Scan(&metric.at.Segment, &metric.at.Offset, &metric.at.Length, &metric.line, &order, &metric.queued, &n); err != nil {
			return nil, err
		}
		out = append(out, metric)
	}
	return out, rows.Err()
}

func (s Store) readMetrics(query string, arg any) ([]metrics.Envelope, error) {
	var stored []storedMetric
	err := s.handle.engine.DB.View(tier1.RootContext{}, func(tx *sql.Tx) (err error) {
		stored, err = storedMetrics(tx, query, arg)
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []metrics.Envelope
	decode := func(line []byte) {
		var envelope metrics.Envelope
		if json.Unmarshal(line, &envelope) == nil {
			out = append(out, envelope)
		}
	}
	for _, metric := range stored {
		if metric.queued {
			decode(metric.line)
			continue
		}
		err := s.handle.metrics.Read(metric.at, func(record segment.Record) error {
			decode(record.Payload)
			return nil
		})
		if err != nil && !errors.Is(err, segment.ErrRetired) {
			return nil, err
		}
	}
	return out, nil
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
		removed = 0
		for _, query := range []string{pruneIndexed, pruneTail} {
			result, err := tx.ExecContext(tier1.RootContext{}, query, before.UnixNano())
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			removed += int(count)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, s.handle.engine.DB.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		return retireUnindexed(tx, s.handle.metrics)
	})
}

func retireUnindexed(tx *sql.Tx, log *segment.Log) (err error) {
	if _, err := tx.ExecContext(tier1.RootContext{}, lockIndex); err != nil {
		return err
	}
	manifest, err := log.Manifest()
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(tier1.RootContext{}, liveSegments)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	live := map[uint64]bool{}
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		live[id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var unindexed []uint64
	for _, sealed := range manifest.Segments {
		if !live[sealed.ID] {
			unindexed = append(unindexed, sealed.ID)
		}
	}
	return log.Retire(unindexed)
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
