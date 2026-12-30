package artifact

import (
	"context"
	"database/sql"
)

func index(ctx context.Context, tx *sql.Tx, head header, content, record []byte) error {
	uri, err := ParseURI(head.URI)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO stream_index (stream, seq, segment_id, offset, length, kind, at, payload)
		VALUES (?, ?, 0, 0, ?, ?, ?, ?)`, head.URI, head.Rev, len(record), recordKind, head.At, record); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO artifacts
		(uri, scope, run_id, stage, name, rev, glossary_hash, content_hash, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(uri) DO UPDATE SET rev = excluded.rev, glossary_hash = excluded.glossary_hash, content_hash = excluded.content_hash,
			updated_at = excluded.updated_at
		WHERE excluded.rev >= artifacts.rev`,
		head.URI, uri.Scope, uri.RunID, uri.Stage, uri.Name, head.Rev, head.GlossaryHash, contentHash(content), head.At, head.At)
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
	_, err := tx.ExecContext(ctx, `UPDATE artifacts SET rev = rev WHERE 0`)
	return err
}
