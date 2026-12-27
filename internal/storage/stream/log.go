package stream

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	namespace = "journal/"
	streams   = `stream >= 'journal/' AND stream < 'journal0'`

	selectMeta = `SELECT value FROM kv_state WHERE bucket = ? AND key = ?`
	selectSize = `SELECT head_offset FROM stream_meta WHERE stream = ?`
	listFamily = `SELECT k.key, k.value, COALESCE(m.updated_at, 0),
		(SELECT COALESCE(SUM(length), 0) FROM stream_index WHERE stream = ?1 || k.key)
		+ (SELECT COALESCE(SUM(LENGTH(payload)), 0) FROM stream_tail WHERE stream = ?1 || k.key)
		FROM kv_state k LEFT JOIN stream_meta m ON m.stream = ?1 || k.key WHERE k.bucket = ?2`
	selectChunks = `SELECT segment_id, offset, length, NULL, seq FROM stream_index WHERE stream = ?1
		UNION ALL SELECT 0, 0, 0, payload, seq FROM stream_tail WHERE stream = ?1 ORDER BY 5`
	liveSegments = `SELECT DISTINCT segment_id FROM stream_index WHERE ` + streams
)

type ID struct {
	Family string
	Key    string
}

func (id ID) bucket() string { return namespace + id.Family }

func (id ID) prefix() string { return id.bucket() + ":" }

func (id ID) name() string { return id.prefix() + id.Key }

type Entry struct {
	Key      string
	Meta     []byte
	Size     int64
	Modified time.Time
}

type Log struct {
	path     string
	db       *tier1.DB
	segments *segment.Log
	refs     int
}

var shared = struct {
	sync.Mutex
	logs map[string]*Log
}{logs: map[string]*Log{}}

func Open(agentDir string) (*Log, error) {
	abs, err := filepath.Abs(agentDir)
	if err != nil {
		return nil, err
	}
	shared.Lock()
	defer shared.Unlock()
	if log := shared.logs[abs]; log != nil {
		log.refs++
		return log, nil
	}
	db, err := tier1.OpenSQLite(tier1.RootContext{}, storage.StatePath(abs), 0)
	if err != nil {
		return nil, err
	}
	segments, err := storage.OpenStreamLog(abs)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	log := &Log{path: abs, db: db, segments: segments, refs: 1}
	shared.logs[abs] = log
	return log, nil
}

func OpenReadOnly(agentDir string) (*Log, error) {
	stored, err := storage.Exists(agentDir)
	if err != nil {
		return nil, err
	}
	if !stored {
		return nil, fmt.Errorf("stream: no store in %s: %w", agentDir, fs.ErrNotExist)
	}
	db, err := tier1.OpenSQLiteReadOnly(tier1.RootContext{}, storage.StatePath(agentDir))
	if err != nil {
		return nil, err
	}
	segments, err := storage.OpenStreamLogReadOnly(agentDir)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return &Log{db: db, segments: segments}, nil
}

func (l *Log) Close() error {
	shared.Lock()
	defer shared.Unlock()
	if l.path != "" {
		if l.refs--; l.refs > 0 {
			return nil
		}
		delete(shared.logs, l.path)
	}
	return errors.Join(l.segments.Close(), l.db.Close())
}

func (l *Log) DB() *tier1.DB { return l.db }

func (l *Log) Meta(id ID) (value []byte, err error) {
	err = l.db.View(tier1.RootContext{}, func(tx *sql.Tx) error {
		return tx.QueryRowContext(tier1.RootContext{}, selectMeta, id.bucket(), id.Key).Scan(&value)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("stream: %s %q: %w", id.Family, id.Key, fs.ErrNotExist)
	}
	return value, err
}

func (l *Log) Size(id ID) (size int64, err error) {
	err = l.db.View(tier1.RootContext{}, func(tx *sql.Tx) error {
		return tx.QueryRowContext(tier1.RootContext{}, selectSize, id.name()).Scan(&size)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return size, err
}

func (l *Log) List(family string) (entries []Entry, err error) {
	id := ID{Family: family}
	err = l.db.View(tier1.RootContext{}, func(tx *sql.Tx) (err error) {
		rows, err := tx.QueryContext(tier1.RootContext{}, listFamily, id.prefix(), id.bucket())
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, rows.Close()) }()
		for rows.Next() {
			var entry Entry
			var modified int64
			if err := rows.Scan(&entry.Key, &entry.Meta, &modified, &entry.Size); err != nil {
				return err
			}
			entry.Modified = time.Unix(0, modified)
			entries = append(entries, entry)
		}
		return rows.Err()
	})
	return entries, err
}

type chunk struct {
	at   segment.Location
	tail []byte
}

var readBuffers = sync.Pool{New: func() any { return new([]byte) }}

type reader struct {
	segments  *segment.Log
	chunks    []chunk
	buffer    *[]byte
	current   bytes.Reader
	remaining int64
}

func (r *reader) Read(into []byte) (int, error) {
	for r.remaining > 0 && r.current.Len() == 0 && len(r.chunks) > 0 {
		next := r.chunks[0]
		r.chunks = r.chunks[1:]
		if next.tail != nil {
			r.current.Reset(next.tail)
			continue
		}
		if err := r.segments.Read(next.at, r.hold); err != nil {
			r.release()
			return 0, err
		}
		r.current.Reset(*r.buffer)
	}
	if r.remaining <= 0 || r.current.Len() == 0 {
		r.release()
		return 0, io.EOF
	}
	n, err := r.current.Read(into[:min(int64(len(into)), r.remaining)])
	if r.remaining -= int64(n); r.remaining == 0 {
		r.release()
	}
	return n, err
}

func (r *reader) hold(record segment.Record) error {
	if r.buffer == nil {
		pooled, ok := readBuffers.Get().(*[]byte)
		if !ok {
			pooled = new([]byte)
		}
		r.buffer = pooled
	}
	*r.buffer = append((*r.buffer)[:0], record.Payload...)
	return nil
}

func (r *reader) release() {
	if r.buffer == nil {
		return
	}
	r.current.Reset(nil)
	if cap(*r.buffer) <= chunkBytes {
		readBuffers.Put(r.buffer)
	}
	r.buffer = nil
}

func (l *Log) Reader(id ID, size int64) (io.Reader, error) {
	out := &reader{segments: l.segments, remaining: size}
	err := l.db.View(tier1.RootContext{}, func(tx *sql.Tx) (err error) {
		out.chunks, err = chunksOf(tx, id.name())
		return err
	})
	return out, err
}

func chunksOf(tx *sql.Tx, name string) (chunks []chunk, err error) {
	rows, err := tx.QueryContext(tier1.RootContext{}, selectChunks, name)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var next chunk
		var seq int64
		if err := rows.Scan(&next.at.Segment, &next.at.Offset, &next.at.Length, &next.tail, &seq); err != nil {
			return nil, err
		}
		chunks = append(chunks, next)
	}
	return chunks, rows.Err()
}
