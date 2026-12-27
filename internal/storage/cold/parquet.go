package cold

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	partitionsDirName = "cold"
	exportLockSuffix  = ".lock"
	partitionDayForm  = "20060102"
	rowGroupBytes     = 4 << 20
	readBatchRows     = 16
	dirPerm           = 0o700
	filePerm          = 0o600
)

var ErrNotArchived = errors.New("cold: no partition holds the record")

type row struct {
	Segment uint64 `parquet:"segment"`
	Offset  int64  `parquet:"offset"`
	Kind    int32  `parquet:"kind"`
	Flags   int32  `parquet:"flags"`
	Payload []byte `parquet:"payload"`
}

type Exporter struct {
	db    *tier1.DB
	log   *segment.Log
	dir   string
	kinds map[byte]string
}

func NewExporter(db *tier1.DB, log *segment.Log, storageDir string, kinds map[byte]string) *Exporter {
	return &Exporter{db: db, log: log, dir: filepath.Join(storageDir, partitionsDirName), kinds: kinds}
}

type partition struct {
	name     string
	file     *os.File
	writer   *parquet.GenericWriter[row]
	buffered int
	rows     int64
	first    uint64
	last     uint64
}

func (p *partition) add(at segment.Location, record segment.Record) error {
	written := row{Segment: at.Segment, Offset: at.Offset, Kind: int32(record.Kind), Flags: int32(record.Flags), Payload: record.Payload}
	if _, err := p.writer.Write([]row{written}); err != nil {
		return err
	}
	if p.rows == 0 {
		p.first = at.Segment
	}
	p.last = at.Segment
	p.rows++
	p.buffered += len(record.Payload)
	if p.buffered < rowGroupBytes {
		return nil
	}
	p.buffered = 0
	return p.writer.Flush()
}

func (p *partition) finish() error {
	if err := p.writer.Close(); err != nil {
		return err
	}
	return p.file.Sync()
}

func (e *Exporter) Export(ctx context.Context, now time.Time, age time.Duration) (names []string, err error) {
	unlock, err := fileio.Lock(e.dir + exportLockSuffix)
	if err != nil {
		return nil, fmt.Errorf("cold: lock the export: %w", err)
	}
	defer func() { err = errors.Join(err, unlock()) }()
	sealed, err := e.log.Sealed(now.Add(-age))
	if err != nil || len(sealed) == 0 {
		return nil, err
	}
	if err := os.MkdirAll(e.dir, dirPerm); err != nil {
		return nil, fmt.Errorf("cold: create %s: %w", e.dir, err)
	}
	partitions := map[byte]*partition{}
	recorded := false
	defer func() {
		for _, p := range partitions {
			err = errors.Join(err, p.file.Close())
			if !recorded {
				err = errors.Join(err, os.Remove(p.file.Name()))
			}
		}
	}()
	for _, id := range sealed {
		err := e.log.ScanSegment(id, func(at segment.Location, record segment.Record) error {
			p, ok := partitions[record.Kind]
			if !ok {
				created, err := e.create(record.Kind, now)
				if err != nil {
					return err
				}
				p, partitions[record.Kind] = created, created
			}
			return p.add(at, record)
		})
		if err != nil {
			return nil, fmt.Errorf("cold: export segment %d: %w", id, err)
		}
	}
	for _, p := range partitions {
		if err := p.finish(); err != nil {
			return nil, fmt.Errorf("cold: write %s: %w", p.name, err)
		}
		names = append(names, p.name)
	}
	if err := fileio.SyncDir(e.dir); err != nil {
		return nil, err
	}
	if err := e.record(ctx, now, partitions); err != nil {
		return nil, fmt.Errorf("cold: record partitions: %w", err)
	}
	recorded = true
	if err := e.log.Retire(sealed); err != nil {
		return names, fmt.Errorf("cold: retire exported segments: %w", err)
	}
	return names, nil
}

func (e *Exporter) create(kind byte, now time.Time) (*partition, error) {
	label, ok := e.kinds[kind]
	if !ok {
		return nil, fmt.Errorf("cold: record kind %d has no name", kind)
	}
	day := now.UTC().Format(partitionDayForm)
	name, file, err := createNext(e.dir, func(seq int) string { return fmt.Sprintf("%s-%s-%d.parquet", label, day, seq) })
	if err != nil {
		return nil, err
	}
	return &partition{name: name, file: file, writer: parquet.NewGenericWriter[row](file, parquet.Compression(&parquet.Zstd))}, nil
}

func createNext(dir string, name func(seq int) string) (string, *os.File, error) {
	for seq := 1; ; seq++ {
		candidate := name(seq)
		file, err := os.OpenFile(filepath.Join(dir, candidate), os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return candidate, file, err
	}
}

func (e *Exporter) record(ctx context.Context, now time.Time, partitions map[byte]*partition) error {
	return e.db.Update(ctx, func(tx *sql.Tx) error {
		for kind, p := range partitions {
			if _, err := tx.ExecContext(ctx, `INSERT INTO cold_partitions (name, kind, first_segment, last_segment, rows, created_at)
				VALUES (?, ?, ?, ?, ?, ?)`, p.name, kind, p.first, p.last, p.rows, now.Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (e *Exporter) Read(ctx context.Context, at segment.Location, visit func(segment.Record) error) error {
	var names []string
	err := e.db.View(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, func(rows *sql.Rows) error {
			var name string
			err := rows.Scan(&name)
			names = append(names, name)
			return err
		}, `SELECT name FROM cold_partitions WHERE first_segment <= ? AND last_segment >= ?`, at.Segment, at.Segment)
	})
	if err != nil {
		return fmt.Errorf("cold: find the partition of segment %d: %w", at.Segment, err)
	}
	for _, name := range names {
		found, err := readPartition(filepath.Join(e.dir, name), at, visit)
		if err != nil {
			return fmt.Errorf("cold: read %s: %w", name, err)
		}
		if found {
			return nil
		}
	}
	return fmt.Errorf("%w: segment %d at offset %d", ErrNotArchived, at.Segment, at.Offset)
}

func eachRow(ctx context.Context, tx *sql.Tx, visit func(*sql.Rows) error, query string, args ...any) (err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func readPartition(path string, at segment.Location, visit func(segment.Record) error) (found bool, err error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	opened, err := parquet.OpenFile(file, info.Size())
	if err != nil {
		return false, err
	}
	reader := parquet.NewGenericReader[row](opened)
	defer func() { err = errors.Join(err, reader.Close()) }()
	batch := make([]row, readBatchRows)
	for {
		n, readErr := reader.Read(batch)
		for _, held := range batch[:n] {
			if held.Segment == at.Segment && held.Offset == at.Offset {
				return true, visit(segment.Record{Kind: byte(held.Kind), Flags: byte(held.Flags), Payload: held.Payload})
			}
		}
		if errors.Is(readErr, io.EOF) {
			return false, nil
		}
		if readErr != nil {
			return false, readErr
		}
	}
}
