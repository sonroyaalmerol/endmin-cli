package workflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/partlog"
	"github.com/valyala/fastjson"
)

// metricsDir holds the metrics beside the store: they are most of what is
// recorded, and in the store each record would hold memory while it is kept.
const metricsDir = "metrics"

// metricsBucket and historyBucket held the metrics before.
const (
	metricsBucket = "metrics"
	historyBucket = "metrics_history"
	historyFilled = "~filled"
)

var metricParsers fastjson.ParserPool

func metricLog(dir string) partlog.Log { return partlog.New(dir, metricKey) }

func (s Store) metricLog() partlog.Log { return metricLog(filepath.Join(s.AgentDir, metricsDir)) }

// metricKey puts the metrics of each run in a stream.
func metricKey(line []byte) (string, time.Time) {
	parser := metricParsers.Get()
	defer metricParsers.Put(parser)
	// A line cut by a crash belongs to no run; the readers pass over it.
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

// AppendMetric records one metrics envelope, for its run when it has one. It
// is kept until storage.keep_metrics drops it, even when the run is removed.
func (s Store) AppendMetric(runID string, record metrics.Envelope) error {
	if runID != "" && !ValidRunID(runID) {
		return fmt.Errorf("invalid run id %q", runID)
	}
	if err := s.ready(); err != nil {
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
	return s.metricLog().Append(record.Timestamp, append(data, '\n'))
}

func (s Store) readMetrics(q partlog.Query) ([]metrics.Envelope, error) {
	var out []metrics.Envelope
	err := s.metricLog().Read(q, func(line []byte) error {
		var envelope metrics.Envelope
		if json.Unmarshal(line, &envelope) == nil {
			out = append(out, envelope)
		}
		return nil
	})
	return out, err
}

// ReadMetricHistory returns every envelope of every project recorded at or
// after since, oldest first; a zero since reads them all.
func (s Store) ReadMetricHistory(since time.Time) ([]metrics.Envelope, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	out, err := s.readMetrics(partlog.Query{Since: since})
	slices.SortStableFunc(out, func(a, b metrics.Envelope) int { return a.Timestamp.Compare(b.Timestamp) })
	return out, err
}

// PruneMetricHistory drops the days of history that ended before before.
func (s Store) PruneMetricHistory(before time.Time) (int, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	return s.metricLog().Prune(before)
}

// SealMetricHistory packs the days that are over.
func (s Store) SealMetricHistory(now time.Time) error {
	if err := s.ready(); err != nil {
		return err
	}
	return s.metricLog().Seal(now)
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
	logged, err := s.readMetrics(partlog.Query{Stream: runID})
	return append(out, logged...), err
}

// moveMetrics takes the metrics older versions kept in the store out of it,
// each once although most were kept twice.
func (s Store) moveMetrics() (err error) {
	stored := false
	look := func(tx *kv.Tx) error {
		stored = tx.Has(metricsBucket) || tx.Has(historyBucket)
		return nil
	}
	if err := s.db.View(look); err != nil || !stored {
		return err
	}
	root := filepath.Join(s.AgentDir, metricsDir)
	moving := root + ".moving"
	unlock, err := fileio.Lock(root + ".move.lock")
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, unlock)
	if err := s.db.View(look); err != nil || !stored {
		return err
	}
	// Built aside, so that a move cut short starts over without doubling any.
	if err := os.RemoveAll(moving); err != nil {
		return err
	}
	if err := s.db.View(func(tx *kv.Tx) error { return unpackMetrics(tx, metricLog(moving)) }); err != nil {
		return err
	}
	if err := joinMetrics(moving, root); err != nil {
		return err
	}
	return errors.Join(s.db.DropBuckets(metricsBucket, historyBucket), s.metricLog().Seal(time.Now()))
}

func unpackMetrics(tx *kv.Tx, log partlog.Log) error {
	seed := maphash.MakeSeed()
	written := map[uint64]int{}
	var day time.Time
	var lines []byte
	flush := func() error {
		if len(lines) == 0 {
			return nil
		}
		err := log.Append(day, lines)
		lines = lines[:0]
		return err
	}
	add := func(value []byte, runID string) error {
		stream, at := metricKey(value)
		if at.IsZero() {
			return nil
		}
		if stream != runID && runID != "" {
			var envelope metrics.Envelope
			if err := json.Unmarshal(value, &envelope); err != nil {
				return err
			}
			envelope.Scope.RunID = runID
			var err error
			if value, err = json.Marshal(envelope); err != nil {
				return err
			}
		}
		if at = at.UTC().Truncate(24 * time.Hour); !at.Equal(day) || len(lines) >= 1<<20 {
			if err := flush(); err != nil {
				return err
			}
			day = at
		}
		lines = append(append(lines, value...), '\n')
		return nil
	}
	if err := tx.Scan(metricsBucket, "", func(key string, value []byte) error {
		runID, _, _ := strings.Cut(key, "/")
		written[maphash.Bytes(seed, value)]++
		return add(value, runID)
	}); err != nil {
		return err
	}
	if err := tx.Scan(historyBucket, "", func(key string, value []byte) error {
		if key == historyFilled {
			return nil
		}
		if sum := maphash.Bytes(seed, value); written[sum] > 0 {
			written[sum]--
			return nil
		}
		return add(value, "")
	}); err != nil {
		return err
	}
	return flush()
}

// joinMetrics moves the log at from to root, after what root has already.
func joinMetrics(from, root string) error {
	if _, err := os.Stat(from); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return os.Rename(from, root)
	}
	log := metricLog(root)
	if err := metricLog(from).Read(partlog.Query{}, func(line []byte) error {
		_, at := metricKey(line)
		return log.Append(at, append(slices.Clip(line), '\n'))
	}); err != nil {
		return err
	}
	return os.RemoveAll(from)
}
