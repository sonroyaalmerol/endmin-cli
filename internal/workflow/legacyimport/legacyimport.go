// Package legacyimport moves the key-value store of an older version into the database.
package legacyimport

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"hash/maphash"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/migrate"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	FilesBucket   = "files"
	MetricsBucket = "metrics"
	HistoryBucket = "metrics_history"
	HistoryFilled = "~filled"

	keptPrefix  = "legacy/"
	modeBytes   = 4
	valueHeader = 12

	insertState = `INSERT OR REPLACE INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, unixepoch())`
	countStored = `SELECT (SELECT COUNT(*) FROM vfs_files)
		+ (SELECT COUNT(*) FROM kv_state WHERE bucket = ? OR bucket >= 'legacy/' AND bucket < 'legacy0')`
)

var retiredBuckets = []string{"kvec", "kchunk", "kedge", "kentity"}

type Workspace struct {
	BriefBucket  string
	PutFile      func(tx *sql.Tx, key string, data []byte, perm fs.FileMode, mtime time.Time) error
	IsHandoff    func(key string) bool
	MetricKey    func(line []byte) (string, time.Time)
	QueueMetric  func(tx *sql.Tx, runID string, at time.Time, line []byte) error
	CountMetrics func(tx *sql.Tx) (int, error)
}

func Destination(workspace Workspace) migrate.Destination[migrate.Entry] {
	stored := &storeImport{Workspace: workspace, seed: maphash.MakeSeed()}
	return migrate.Destination[migrate.Entry]{Write: stored.write, Count: stored.count}
}

type storeImport struct {
	Workspace
	seed maphash.Seed

	tx        *sql.Tx
	inMetrics map[uint64]int
	discarded int
	handoffs  []migrate.Entry
}

func (i *storeImport) join(tx *sql.Tx) {
	if i.tx != tx {
		i.tx, i.inMetrics, i.discarded, i.handoffs = tx, map[uint64]int{}, 0, nil
	}
}

func (i *storeImport) putLegacy(tx *sql.Tx, entry migrate.Entry) error {
	return i.PutFile(tx, entry.Key,
		entry.Value[valueHeader:],
		fs.FileMode(binary.BigEndian.Uint32(entry.Value)),
		time.Unix(0, int64(binary.BigEndian.Uint64(entry.Value[modeBytes:valueHeader]))),
	)
}

func (i *storeImport) write(tx *sql.Tx, entry migrate.Entry) error {
	i.join(tx)
	switch {
	case entry.Bucket == FilesBucket && len(entry.Value) >= valueHeader:
		if i.IsHandoff(entry.Key) {
			i.handoffs = append(i.handoffs, entry)
			return nil
		}
		return i.putLegacy(tx, entry)
	case entry.Bucket == MetricsBucket:
		runID, _, _ := strings.Cut(entry.Key, "/")
		i.inMetrics[maphash.Bytes(i.seed, entry.Value)]++
		return i.addMetric(tx, entry.Value, runID)
	case entry.Bucket == HistoryBucket:
		sum := maphash.Bytes(i.seed, entry.Value)
		if entry.Key == HistoryFilled || i.inMetrics[sum] > 0 {
			i.inMetrics[sum]--
			i.discarded++
			return nil
		}
		return i.addMetric(tx, entry.Value, "")
	case slices.Contains(retiredBuckets, entry.Bucket):
		i.discarded++
		return nil
	}
	bucket := entry.Bucket
	if bucket != i.BriefBucket {
		bucket = keptPrefix + bucket
	}
	_, err := tx.ExecContext(tier1.RootContext{}, insertState, bucket, entry.Key, entry.Value)
	return err
}

func (i *storeImport) addMetric(tx *sql.Tx, line []byte, runID string) error {
	stream, at := i.MetricKey(line)
	if at.IsZero() {
		i.discarded++
		return nil
	}
	if runID != "" && stream != runID {
		var envelope metrics.Envelope
		if err := json.Unmarshal(line, &envelope); err != nil {
			return err
		}
		envelope.Scope.RunID = runID
		var err error
		if line, err = json.Marshal(envelope); err != nil {
			return err
		}
	}
	if runID != "" {
		stream = runID
	}
	return i.QueueMetric(tx, stream, at, line)
}

func (i *storeImport) count(tx *sql.Tx) (int, error) {
	i.join(tx)
	for _, entry := range i.handoffs {
		if err := i.putLegacy(tx, entry); err != nil {
			return 0, err
		}
	}
	i.handoffs = nil
	logged, err := i.CountMetrics(tx)
	if err != nil {
		return 0, err
	}
	var stored int
	err = tx.QueryRowContext(tier1.RootContext{}, countStored, i.BriefBucket).Scan(&stored)
	return stored + logged + i.discarded, err
}
