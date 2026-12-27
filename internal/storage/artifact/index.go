package artifact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
)

const (
	checkpointBucket = "storage"
	checkpointKey    = "manifest"
)

func index(ctx context.Context, tx *sql.Tx, at segment.Location, head header, content []byte) error {
	uri, err := ParseURI(head.URI)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO stream_index (stream, seq, segment_id, offset, length, kind, at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, head.URI, head.Rev, at.Segment, at.Offset, at.Length, RecordKind, head.At); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO artifacts
		(uri, scope, run_id, stage, name, rev, glossary_hash, content_hash, segment_id, content_offset, content_length, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(uri) DO UPDATE SET rev = excluded.rev, glossary_hash = excluded.glossary_hash, content_hash = excluded.content_hash,
			segment_id = excluded.segment_id, content_offset = excluded.content_offset, content_length = excluded.content_length, updated_at = excluded.updated_at
		WHERE excluded.rev >= artifacts.rev`,
		head.URI, uri.Scope, uri.RunID, uri.Stage, uri.Name, head.Rev, head.GlossaryHash, contentHash(content), at.Segment, at.Offset, at.Length, head.At, head.At)
	if err != nil {
		return err
	}
	latest, err := result.RowsAffected()
	if err != nil || latest == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM artifacts_fts WHERE uri = ?`, head.URI); err != nil {
		return err
	}
	heading := uri.Name
	if outline := Outline(content); len(outline) > 0 && outline[0].Title != "" {
		heading = outline[0].Title
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO artifacts_fts (uri, title, body) VALUES (?, ?, ?)`, head.URI, heading, string(content))
	return err
}

func lockForWriting(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE kv_state SET value = value WHERE bucket = ? AND key = ?`, checkpointBucket, checkpointKey)
	return err
}

func checkpoint(ctx context.Context, tx *sql.Tx) (uint64, error) {
	var number uint64
	err := tx.QueryRowContext(ctx, `SELECT value FROM kv_state WHERE bucket = ? AND key = ?`, checkpointBucket, checkpointKey).Scan(&number)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return number, err
}

func saveCheckpoint(ctx context.Context, tx *sql.Tx, number uint64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, unixepoch())
		ON CONFLICT(bucket, key) DO UPDATE SET value = MAX(kv_state.value, excluded.value), updated_at = excluded.updated_at`, checkpointBucket, checkpointKey, number)
	return err
}

func Recover(ctx context.Context, db database, dir string) (*segment.Log, error) {
	var log *segment.Log
	err := db.Update(ctx, func(tx *sql.Tx) error {
		if err := lockForWriting(ctx, tx); err != nil {
			return err
		}
		last, err := checkpoint(ctx, tx)
		if err != nil {
			return err
		}
		if log != nil {
			if err := log.Close(); err != nil {
				return err
			}
		}
		log, err = segment.Open(dir, segment.Options{Checkpoint: last, Replay: func(at segment.Location, record segment.Record) error {
			if record.Kind != RecordKind {
				return nil
			}
			head, content, err := decodeRecord(record.Payload)
			if err != nil {
				return err
			}
			return index(ctx, tx, at, head, content)
		}})
		if err != nil {
			return err
		}
		manifest, err := log.Manifest()
		if err != nil {
			return err
		}
		return saveCheckpoint(ctx, tx, manifest.Number)
	})
	if err != nil {
		err = fmt.Errorf("artifact: recover %s from %s: %w", filepath.Base(db.Path()), dir, err)
		if log != nil {
			err = errors.Join(err, log.Close())
		}
		return nil, err
	}
	return log, nil
}
