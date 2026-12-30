package tier1

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

type migration struct {
	version    int
	schema     Schema
	statements []string
	columns    []column
}

type column struct {
	table      string
	name       string
	definition string
}

var migrations = []migration{
	{
		version: 1,
		schema:  SchemaState,
		statements: []string{
			`CREATE TABLE IF NOT EXISTS kv_state (
				bucket TEXT NOT NULL,
				key TEXT NOT NULL,
				value BLOB NOT NULL,
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (bucket, key)
			)`,
			`CREATE TABLE IF NOT EXISTS artifacts (
				uri TEXT PRIMARY KEY,
				scope TEXT NOT NULL,
				run_id TEXT NOT NULL,
				stage TEXT NOT NULL,
				name TEXT NOT NULL,
				rev INTEGER NOT NULL,
				glossary_hash TEXT NOT NULL DEFAULT '',
				content_hash TEXT NOT NULL,
				segment_id INTEGER NOT NULL DEFAULT 0,
				content_offset INTEGER NOT NULL DEFAULT 0,
				content_length INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE VIRTUAL TABLE IF NOT EXISTS artifacts_fts USING fts5(uri UNINDEXED, title, body)`,
			`CREATE TABLE IF NOT EXISTS memory_instructions (
				scope TEXT NOT NULL,
				audience TEXT NOT NULL DEFAULT '',
				content TEXT NOT NULL,
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (scope, audience)
			)`,
			`CREATE TABLE IF NOT EXISTS memory_rules (
				scope TEXT NOT NULL,
				name TEXT NOT NULL,
				category TEXT NOT NULL DEFAULT '',
				globs TEXT NOT NULL DEFAULT '',
				content TEXT NOT NULL,
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (scope, name)
			)`,
			`CREATE TABLE IF NOT EXISTS memory_topics (
				scope TEXT NOT NULL,
				slug TEXT NOT NULL,
				title TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL DEFAULT 'curated',
				content TEXT NOT NULL,
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (scope, slug)
			)`,
			`CREATE TABLE IF NOT EXISTS memory_meta (
				key TEXT PRIMARY KEY,
				value BLOB NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS stream_index (
				stream TEXT NOT NULL,
				seq INTEGER NOT NULL,
				segment_id INTEGER NOT NULL,
				offset INTEGER NOT NULL,
				length INTEGER NOT NULL,
				kind INTEGER NOT NULL DEFAULT 0,
				flags INTEGER NOT NULL DEFAULT 0,
				at INTEGER NOT NULL,
				PRIMARY KEY (stream, seq)
			)`,
			`CREATE INDEX IF NOT EXISTS stream_index_segment ON stream_index (segment_id, offset)`,
			`CREATE TABLE IF NOT EXISTS stream_meta (
				stream TEXT PRIMARY KEY,
				head_segment INTEGER NOT NULL DEFAULT 0,
				head_offset INTEGER NOT NULL DEFAULT 0,
				count INTEGER NOT NULL DEFAULT 0,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS vfs_files (
				path TEXT PRIMARY KEY,
				content BLOB NOT NULL,
				mode INTEGER NOT NULL DEFAULT 0,
				mod_time INTEGER NOT NULL,
				size INTEGER NOT NULL
			)`,
		},
	},
	{
		version: 2,
		schema:  SchemaState,
		statements: []string{
			`CREATE TABLE IF NOT EXISTS cold_partitions (
				name TEXT PRIMARY KEY,
				kind INTEGER NOT NULL,
				first_segment INTEGER NOT NULL,
				last_segment INTEGER NOT NULL,
				rows INTEGER NOT NULL,
				created_at INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS vector_entries (
				uri TEXT PRIMARY KEY,
				shard TEXT NOT NULL,
				row INTEGER NOT NULL
			)`,
		},
	},
	{
		version: 3,
		schema:  SchemaState,
		statements: []string{
			`CREATE INDEX IF NOT EXISTS vfs_files_listing ON vfs_files (path, mode, mod_time, size)`,
		},
	},
	{
		version: 4,
		schema:  SchemaState,
		statements: []string{
			`CREATE TABLE IF NOT EXISTS metric_tail (
				stream TEXT NOT NULL,
				at INTEGER NOT NULL,
				line BLOB NOT NULL
			)`,
		},
	},
	{
		version: 5,
		schema:  SchemaState,
		statements: []string{
			`CREATE TABLE IF NOT EXISTS stream_tail (
				stream TEXT NOT NULL,
				seq INTEGER NOT NULL,
				payload BLOB NOT NULL,
				PRIMARY KEY (stream, seq)
			)`,
		},
	},
	{
		version: 6,
		schema:  SchemaState,
		columns: []column{
			{table: "memory_rules", name: "provenance", definition: "TEXT NOT NULL DEFAULT ''"},
			{table: "memory_topics", name: "provenance", definition: "TEXT NOT NULL DEFAULT ''"},
		},
	},
	{
		version: 7,
		schema:  SchemaState,
		columns: []column{{table: "stream_index", name: "payload", definition: "BLOB"}},
	},
	{
		version: 8,
		schema:  SchemaState,
		statements: []string{
			`DROP TABLE IF EXISTS cold_partitions`,
			`DROP INDEX IF EXISTS stream_index_segment`,
			`CREATE INDEX IF NOT EXISTS stream_index_unmoved ON stream_index (segment_id, offset) WHERE payload IS NULL`,
			`CREATE INDEX IF NOT EXISTS stream_index_metrics ON stream_index (at) WHERE stream >= 'metrics:' AND stream < 'metrics;'`,
		},
	},
	{
		version: 1,
		schema:  SchemaSettings,
		statements: []string{
			`CREATE TABLE IF NOT EXISTS meta (
				key TEXT PRIMARY KEY,
				value BLOB NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS "values" (
				key TEXT PRIMARY KEY,
				value BLOB NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS secrets (
				name TEXT PRIMARY KEY,
				value BLOB NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS docs (
				name TEXT PRIMARY KEY,
				value BLOB NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS version (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				value INTEGER NOT NULL DEFAULT 0
			)`,
			`INSERT OR IGNORE INTO version (id, value) VALUES (1, 0)`,
		},
	},
}

func (db *DB) migrate(ctx context.Context) error {
	return db.Update(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS migrations (
			schema TEXT NOT NULL,
			version INTEGER NOT NULL,
			applied_at INTEGER NOT NULL,
			PRIMARY KEY (schema, version)
		)`); err != nil {
			return err
		}
		for _, m := range currentMigrations(db.schema) {
			var applied int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM migrations WHERE schema = ? AND version = ?`, db.schemaName(), m.version).Scan(&applied); err != nil {
				return err
			}
			if applied > 0 {
				continue
			}
			for _, stmt := range m.statements {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("migration %d: %w", m.version, err)
				}
			}
			for _, c := range m.columns {
				if err := addColumn(ctx, tx, c); err != nil {
					return fmt.Errorf("migration %d: %w", m.version, err)
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO migrations (schema, version, applied_at) VALUES (?, ?, unixepoch())`, db.schemaName(), m.version); err != nil {
				return err
			}
		}
		return nil
	})
}

// ErrOutdated is a database that only an open for writing brings up to date.
var ErrOutdated = errors.New("an older version of endmin wrote this store; start endmin once to update it")

func (db *DB) current(ctx context.Context) error {
	known := currentMigrations(db.schema)
	return db.View(ctx, func(tx *sql.Tx) error {
		var applied int
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM migrations WHERE schema = ?`, db.schemaName()).Scan(&applied)
		if err == nil && applied < known[len(known)-1].version {
			err = ErrOutdated
		}
		return err
	})
}

func addColumn(ctx context.Context, tx *sql.Tx, c column) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.name).Scan(&present); err != nil || present > 0 {
		return err
	}
	_, err := tx.ExecContext(ctx, "ALTER TABLE "+c.table+" ADD COLUMN "+c.name+" "+c.definition)
	return err
}

func currentMigrations(schema Schema) []migration {
	var out []migration
	for _, m := range migrations {
		if m.schema == schema {
			out = append(out, m)
		}
	}
	return out
}

func (db *DB) schemaName() string {
	switch db.schema {
	case SchemaState:
		return "state"
	case SchemaSettings:
		return "settings"
	default:
		return ""
	}
}

func (db *DB) SchemaName() string {
	return db.schemaName()
}
