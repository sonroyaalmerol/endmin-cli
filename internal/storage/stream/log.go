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
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/packed"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	namespace = "journal/"

	selectMeta = `SELECT value FROM kv_state WHERE bucket = ? AND key = ?`
	selectSize = `SELECT head_offset FROM stream_meta WHERE stream = ?`
	listFamily = `SELECT k.key, k.value, COALESCE(m.updated_at, 0),
		(SELECT COALESCE(SUM(length), 0) FROM stream_index WHERE stream = ?1 || k.key)
		+ (SELECT COALESCE(SUM(LENGTH(payload)), 0) FROM stream_tail WHERE stream = ?1 || k.key)
		FROM kv_state k LEFT JOIN stream_meta m ON m.stream = ?1 || k.key WHERE k.bucket = ?2`
	selectChunks = `SELECT seq, NULL FROM stream_index WHERE stream = ?1
		UNION ALL SELECT seq, payload FROM stream_tail WHERE stream = ?1 ORDER BY 1`
	selectChunk = `SELECT payload FROM stream_index WHERE stream = ? AND seq = ?`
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
	path string
	db   *tier1.DB
	refs int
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
	db, err := storage.OpenState(tier1.RootContext{}, abs)
	if err != nil {
		return nil, err
	}
	log := &Log{path: abs, db: db, refs: 1}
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
	return &Log{db: db}, nil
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
	return l.db.Close()
}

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
	seq  int64
	tail []byte
}

var readBuffers = sync.Pool{New: func() any { return new([]byte) }}

type reader struct {
	db        *tier1.DB
	name      string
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
		if err := r.load(next.seq); err != nil {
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

func (r *reader) load(seq int64) error {
	if r.buffer == nil {
		pooled, ok := readBuffers.Get().(*[]byte)
		if !ok {
			pooled = new([]byte)
		}
		r.buffer = pooled
	}
	err := r.db.View(tier1.RootContext{}, func(tx *sql.Tx) (err error) {
		*r.buffer, err = packed.Read(tier1.RootContext{}, tx, (*r.buffer)[:0], selectChunk, r.name, seq)
		return err
	})
	if err != nil {
		return fmt.Errorf("stream: read %s at %d: %w", r.name, seq, err)
	}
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
	out := &reader{db: l.db, name: id.name(), remaining: size}
	err := l.db.View(tier1.RootContext{}, func(tx *sql.Tx) (err error) {
		out.chunks, err = chunksOf(tx, out.name)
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
		if err := rows.Scan(&next.seq, &next.tail); err != nil {
			return nil, err
		}
		chunks = append(chunks, next)
	}
	return chunks, rows.Err()
}
