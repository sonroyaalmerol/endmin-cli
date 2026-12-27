package stream

import (
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	recordKind byte = 1
	tailLimit       = 256 << 10
	chunkBytes      = 1 << 20

	lockStreams = `UPDATE stream_meta SET count = count WHERE 0`
	advance     = `INSERT INTO stream_meta (stream, count, head_offset, updated_at) VALUES (?1, 1, ?2, ?3)
		ON CONFLICT(stream) DO UPDATE SET count = count + 1, head_offset = head_offset + ?2, updated_at = ?3
		RETURNING count, head_offset`
	reserve    = `UPDATE stream_meta SET count = count + ?2 WHERE stream = ?1 RETURNING count`
	insertTail = `INSERT INTO stream_tail (stream, seq, payload) VALUES (?, ?, ?)`
	tailBytes  = `SELECT COALESCE(SUM(LENGTH(payload)), 0) FROM stream_tail WHERE stream = ?`
	selectTail = `SELECT payload FROM stream_tail WHERE stream = ? ORDER BY seq`
	dropTail   = `DELETE FROM stream_tail WHERE stream = ?`
	indexChunk = `INSERT INTO stream_index (stream, seq, segment_id, offset, length, kind, at) VALUES (?, ?, ?, ?, ?, ?, ?)`
	dropIndex  = `DELETE FROM stream_index WHERE stream = ?`
	dropStream = `DELETE FROM stream_meta WHERE stream = ?`
	putMeta    = `INSERT OR REPLACE INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, unixepoch())`
	dropMeta   = `DELETE FROM kv_state WHERE bucket = ? AND key = ?`
	countMeta  = `SELECT COUNT(*) FROM kv_state WHERE bucket = ?`
)

type Writer struct {
	log  *Log
	tx   *sql.Tx
	full *[]ID
}

func (l *Log) Writer(tx *sql.Tx) Writer { return Writer{log: l, tx: tx, full: new([]ID)} }

func (l *Log) Update(fn func(Writer) error) error {
	var full []ID
	if err := l.locked(func(w Writer) error {
		err := fn(w)
		full = *w.full
		return err
	}); err != nil {
		return err
	}
	l.TryCompact(full...)
	return nil
}

func (l *Log) locked(fn func(Writer) error) error {
	return l.db.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(tier1.RootContext{}, lockStreams); err != nil {
			return err
		}
		return fn(l.Writer(tx))
	})
}

func (l *Log) Compact(id ID) (compacted bool, err error) {
	err = l.locked(func(w Writer) (err error) {
		compacted, err = w.compact(id)
		return err
	})
	return compacted && err == nil, err
}

func (l *Log) TryCompact(ids ...ID) {
	for _, id := range ids {
		if _, err := l.Compact(id); err != nil {
			slog.Warn("stream: compaction left for later", "stream", id.name(), "error", err)
		}
	}
}

func (w Writer) exec(query string, args ...any) error {
	_, err := w.tx.ExecContext(tier1.RootContext{}, query, args...)
	return err
}

func (w Writer) SetMeta(id ID, value []byte) error {
	return w.exec(putMeta, id.bucket(), id.Key, value)
}

func (w Writer) Count(family string) (count int, err error) {
	err = w.tx.QueryRowContext(tier1.RootContext{}, countMeta, ID{Family: family}.bucket()).Scan(&count)
	return count, err
}

func (w Writer) Append(id ID, payload []byte, at time.Time) (size int64, err error) {
	name := id.name()
	var seq, queued int64
	if err := w.tx.QueryRowContext(tier1.RootContext{}, advance, name, len(payload), at.UnixNano()).Scan(&seq, &size); err != nil {
		return 0, err
	}
	if err := w.exec(insertTail, name, seq, payload); err != nil {
		return 0, err
	}
	if err := w.tx.QueryRowContext(tier1.RootContext{}, tailBytes, name).Scan(&queued); err != nil {
		return 0, err
	}
	if queued >= tailLimit {
		*w.full = append(*w.full, id)
	}
	return size, nil
}

func (w Writer) tail(name string) (joined []byte, err error) {
	var queued int
	if err := w.tx.QueryRowContext(tier1.RootContext{}, tailBytes, name).Scan(&queued); err != nil || queued == 0 {
		return nil, err
	}
	joined = make([]byte, 0, queued)
	rows, err := w.tx.QueryContext(tier1.RootContext{}, selectTail, name)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var payload sql.RawBytes
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		joined = append(joined, payload...)
	}
	return joined, rows.Err()
}

func (w Writer) compact(id ID) (compacted bool, err error) {
	name := id.name()
	joined, err := w.tail(name)
	if err != nil || len(joined) == 0 {
		return false, err
	}
	var locations []segment.Location
	if _, err := w.log.segments.Write(func(batch *segment.Batch) error {
		for part := range slices.Chunk(joined, chunkBytes) {
			at, err := batch.Append(recordKind, 0, part)
			if err != nil {
				return err
			}
			locations = append(locations, at)
		}
		return nil
	}); err != nil {
		return false, err
	}
	var last int64
	if err := w.tx.QueryRowContext(tier1.RootContext{}, reserve, name, len(locations)).Scan(&last); err != nil {
		return false, err
	}
	first := last - int64(len(locations)) + 1
	for i, at := range locations {
		if err := w.exec(indexChunk, name, first+int64(i), at.Segment, at.Offset, at.Length, recordKind, 0); err != nil {
			return false, err
		}
	}
	return true, w.exec(dropTail, name)
}

func (l *Log) Delete(id ID) error {
	if err := l.Update(func(w Writer) error {
		return errors.Join(
			w.exec(dropIndex, id.name()),
			w.exec(dropTail, id.name()),
			w.exec(dropStream, id.name()),
			w.exec(dropMeta, id.bucket(), id.Key),
		)
	}); err != nil {
		return err
	}
	return l.Update(Writer.retireUnindexed)
}

func (w Writer) retireUnindexed() (err error) {
	manifest, err := w.log.segments.Manifest()
	if err != nil {
		return err
	}
	rows, err := w.tx.QueryContext(tier1.RootContext{}, liveSegments)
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
	return w.log.segments.Retire(unindexed)
}
