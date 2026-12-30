package storage

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/packed"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

// Older versions kept payloads in segment files beside the database, which
// held only where each one was. A frame there is a header and what Pack makes.
const (
	frameMagic     = "EMSG"
	frameChecked   = len(frameMagic) + 4
	frameHeader    = frameChecked + 2 + 4 + 4
	maxFrameBytes  = frameHeader + packed.MaxBytes + packed.MaxBytes>>7
	segmentNameFmt = "seg-%06d.zst"

	lockIndex   = `UPDATE stream_index SET seq = seq WHERE 0`
	unmoved     = `SELECT rowid, stream, segment_id, offset, length FROM stream_index WHERE payload IS NULL ORDER BY segment_id, offset`
	move        = `UPDATE stream_index SET payload = ? WHERE rowid = ?`
	queued      = `SELECT stream, at, line FROM metric_tail ORDER BY rowid`
	dropQueued  = `DELETE FROM metric_tail`
	moveMetrics = `INSERT INTO stream_index (stream, seq, segment_id, offset, length, kind, at, payload)
		VALUES (?1, (SELECT COALESCE(MAX(seq), 0) + 1 FROM stream_index WHERE stream = ?1), 0, 0, LENGTH(?3), 1, ?2, ?3)`
)

var (
	segmentDirs = []string{"segments", "manifests", "streams", "metrics"}
	castagnoli  = crc32.MakeTable(crc32.Castagnoli)
)

// absorbSegments moves the payloads of an older version into the database. The
// files go only once every record is committed. An older version still running
// beside this one may write new files, which the next open moves.
func absorbSegments(ctx context.Context, db *tier1.DB) error {
	dir := filepath.Dir(db.Path())
	var old []string
	for _, name := range segmentDirs {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			old = append(old, path)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if len(old) == 0 {
		return nil
	}
	var unread error
	if err := db.Update(ctx, func(tx *sql.Tx) (err error) {
		if _, err := tx.ExecContext(ctx, lockIndex); err != nil {
			return err
		}
		if unread, err = moveFrames(ctx, tx, dir); err != nil {
			return err
		}
		return moveQueued(ctx, tx)
	}); err != nil {
		return fmt.Errorf("storage: move the segment files into %s: %w", db.Path(), err)
	}
	if unread != nil {
		slog.Warn("storage: some records of an older version could not be read; its files are kept", "dir", dir, "error", unread)
		return nil
	}
	for _, path := range old {
		if err := os.RemoveAll(path); err != nil {
			slog.Warn("storage: segment files that were moved are left behind", "error", err)
		}
	}
	return nil
}

type frame struct {
	row, segment, offset, length int64
	stream                       string
}

func (f frame) path(dir string) string {
	switch {
	case strings.HasPrefix(f.stream, "journal/"):
		dir = filepath.Join(dir, "streams")
	case strings.HasPrefix(f.stream, "metrics:"):
		dir = filepath.Join(dir, "metrics")
	}
	return filepath.Join(dir, "segments", fmt.Sprintf(segmentNameFmt, f.segment))
}

func moveFrames(ctx context.Context, tx *sql.Tx, dir string) (unread, err error) {
	frames, err := unmovedFrames(ctx, tx)
	if err != nil || len(frames) == 0 {
		return nil, err
	}
	update, err := tx.PrepareContext(ctx, move)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, update.Close()) }()
	var file *os.File
	closeFile := func() error {
		if file == nil {
			return nil
		}
		return file.Close()
	}
	defer func() { err = errors.Join(err, closeFile()) }()
	var buffer []byte
	failed := 0
	for _, f := range frames {
		path := f.path(dir)
		if file == nil || file.Name() != path {
			if err := closeFile(); err != nil {
				return nil, err
			}
			if file, err = os.Open(path); err != nil {
				file, unread, failed = nil, err, failed+1
				continue
			}
		}
		payload, err := f.read(file, &buffer)
		if err != nil {
			unread, failed = fmt.Errorf("%s at %d: %w", path, f.offset, err), failed+1
			continue
		}
		if _, err := update.ExecContext(ctx, payload, f.row); err != nil {
			return nil, err
		}
	}
	if failed > 0 {
		unread = fmt.Errorf("%d of %d records, the last: %w", failed, len(frames), unread)
	}
	return unread, nil
}

func unmovedFrames(ctx context.Context, tx *sql.Tx) (frames []frame, err error) {
	rows, err := tx.QueryContext(ctx, unmoved)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var f frame
		if err := rows.Scan(&f.row, &f.stream, &f.segment, &f.offset, &f.length); err != nil {
			return nil, err
		}
		frames = append(frames, f)
	}
	return frames, rows.Err()
}

func (f frame) read(file *os.File, buffer *[]byte) ([]byte, error) {
	if f.length <= int64(frameHeader) || f.length > int64(maxFrameBytes) {
		return nil, packed.ErrCorrupt
	}
	if int64(cap(*buffer)) < f.length {
		*buffer = make([]byte, f.length)
	}
	whole := (*buffer)[:f.length]
	if _, err := file.ReadAt(whole, f.offset); err != nil {
		return nil, err
	}
	if string(whole[:len(frameMagic)]) != frameMagic || binary.BigEndian.Uint32(whole[len(frameMagic):]) != crc32.Checksum(whole[frameChecked:], castagnoli) {
		return nil, packed.ErrCorrupt
	}
	return whole[frameHeader:], nil
}

// moveQueued moves the metrics that waited in a table for a full batch.
func moveQueued(ctx context.Context, tx *sql.Tx) (err error) {
	type metric struct {
		stream string
		at     int64
		line   []byte
	}
	var waiting []metric
	rows, err := tx.QueryContext(ctx, queued)
	if err != nil {
		return err
	}
	for rows.Next() {
		var m metric
		var line []byte
		if err = rows.Scan(&m.stream, &m.at, &line); err != nil {
			break
		}
		if m.line, err = packed.Pack(line); err != nil {
			break
		}
		waiting = append(waiting, m)
	}
	if err := errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, m := range waiting {
		if _, err := tx.ExecContext(ctx, moveMetrics, m.stream, m.at, m.line); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, dropQueued)
	return err
}
