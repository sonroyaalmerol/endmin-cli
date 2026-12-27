package tier1

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	bucketMeta    = "meta"
	bucketValues  = "values"
	bucketSecrets = "secrets"
	bucketDocs    = "docs"
	bucketKVState = "kv_state"
	versionRowID  = 1
)

type bucketSQL struct {
	get     string
	put     string
	del     string
	scan    string
	scanAll string
}

var (
	kvStateGet     = `SELECT value FROM kv_state WHERE bucket = ? AND key = ?`
	kvStatePut     = `INSERT INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, ?) ON CONFLICT(bucket, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`
	kvStateDel     = `DELETE FROM kv_state WHERE bucket = ? AND key = ?`
	kvStateScan    = `SELECT key, value FROM kv_state WHERE bucket = ? AND key >= ? AND key < ? ORDER BY key`
	kvStateScanAll = `SELECT key, value FROM kv_state WHERE bucket = ? AND key >= ? ORDER BY key`

	tieredTables = map[string]bucketSQL{
		bucketMeta: {
			get:     `SELECT value FROM meta WHERE key = ?`,
			put:     `INSERT INTO meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			del:     `DELETE FROM meta WHERE key = ?`,
			scan:    `SELECT key, value FROM meta WHERE key >= ? AND key < ? ORDER BY key`,
			scanAll: `SELECT key, value FROM meta WHERE key >= ? ORDER BY key`,
		},
		bucketValues: {
			get:     `SELECT value FROM "values" WHERE key = ?`,
			put:     `INSERT INTO "values" (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			del:     `DELETE FROM "values" WHERE key = ?`,
			scan:    `SELECT key, value FROM "values" WHERE key >= ? AND key < ? ORDER BY key`,
			scanAll: `SELECT key, value FROM "values" WHERE key >= ? ORDER BY key`,
		},
		bucketSecrets: {
			get:     `SELECT value FROM secrets WHERE name = ?`,
			put:     `INSERT INTO secrets (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			del:     `DELETE FROM secrets WHERE name = ?`,
			scan:    `SELECT name, value FROM secrets WHERE name >= ? AND name < ? ORDER BY name`,
			scanAll: `SELECT name, value FROM secrets WHERE name >= ? ORDER BY name`,
		},
		bucketDocs: {
			get:     `SELECT value FROM docs WHERE name = ?`,
			put:     `INSERT INTO docs (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			del:     `DELETE FROM docs WHERE name = ?`,
			scan:    `SELECT name, value FROM docs WHERE name >= ? AND name < ? ORDER BY name`,
			scanAll: `SELECT name, value FROM docs WHERE name >= ? ORDER BY name`,
		},
	}
)

type Tx struct {
	ctx    context.Context
	tx     *sql.Tx
	schema Schema
	mode   txMode
}

func (tx *Tx) useKVState(bucket string) (bool, error) {
	if tx.schema == SchemaState {
		if bucket == "" {
			return false, errors.New("tier1: state bucket is required")
		}
		return true, nil
	}
	if _, ok := tieredTables[bucket]; !ok {
		return false, fmt.Errorf("tier1: unknown bucket %q for the settings schema", bucket)
	}
	return false, nil
}

func (tx *Tx) Get(bucket, key string) ([]byte, bool, error) {
	state, err := tx.useKVState(bucket)
	if err != nil {
		return nil, false, err
	}
	var raw []byte
	if state {
		err = tx.tx.QueryRowContext(tx.ctx, kvStateGet, bucket, key).Scan(&raw)
	} else {
		err = tx.tx.QueryRowContext(tx.ctx, tieredTables[bucket].get, key).Scan(&raw)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

var ErrReadOnlyTx = errors.New("tier1: cannot write inside a read-only transaction")

func (tx *Tx) Put(bucket, key string, value []byte) error {
	if tx.mode == txRead {
		return ErrReadOnlyTx
	}
	state, err := tx.useKVState(bucket)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	if state {
		_, err = tx.tx.ExecContext(tx.ctx, kvStatePut, bucket, key, value, now)
		return err
	}
	if _, err := tx.tx.ExecContext(tx.ctx, tieredTables[bucket].put, key, value, now); err != nil {
		return err
	}
	return bumpVersionInTx(tx.ctx, tx.tx)
}

func (tx *Tx) Delete(bucket, key string) error {
	if tx.mode == txRead {
		return ErrReadOnlyTx
	}
	state, err := tx.useKVState(bucket)
	if err != nil {
		return err
	}
	if state {
		_, err = tx.tx.ExecContext(tx.ctx, kvStateDel, bucket, key)
		return err
	}
	if _, err := tx.tx.ExecContext(tx.ctx, tieredTables[bucket].del, key); err != nil {
		return err
	}
	return bumpVersionInTx(tx.ctx, tx.tx)
}

func (tx *Tx) Scan(bucket, prefix string, fn func(key string, value []byte) error) error {
	state, err := tx.useKVState(bucket)
	if err != nil {
		return err
	}
	var rows *sql.Rows
	if upper, bounded := nextPrefix(prefix); bounded {
		if state {
			rows, err = tx.tx.QueryContext(tx.ctx, kvStateScan, bucket, prefix, upper)
		} else {
			rows, err = tx.tx.QueryContext(tx.ctx, tieredTables[bucket].scan, prefix, upper)
		}
	} else if state {
		rows, err = tx.tx.QueryContext(tx.ctx, kvStateScanAll, bucket, prefix)
	} else {
		rows, err = tx.tx.QueryContext(tx.ctx, tieredTables[bucket].scanAll, prefix)
	}
	if err != nil {
		return err
	}
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return errors.Join(err, rows.Close())
		}
		if err := fn(key, value); err != nil {
			return errors.Join(err, rows.Close())
		}
	}
	if err := rows.Err(); err != nil {
		return errors.Join(err, rows.Close())
	}
	return rows.Close()
}

func nextPrefix(prefix string) (string, bool) {
	for i := len(prefix) - 1; i >= 0; i-- {
		if prefix[i] == 0xff {
			continue
		}
		next := []byte(prefix[:i+1])
		next[i]++
		return string(next), true
	}
	return "", false
}

func (db *DB) Version(ctx context.Context) (int64, error) {
	ctx = contextOrRoot(ctx)
	if db.schema != SchemaSettings {
		return 0, errors.New("tier1: the monotonic version lives only in the settings schema")
	}
	var version int64
	err := retryBusy(ctx, func() error {
		return db.sql.QueryRowContext(ctx, `SELECT value FROM version WHERE id = ?`, versionRowID).Scan(&version)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return version, nil
}

func bumpVersionInTx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE version SET value = value + 1 WHERE id = ?`, versionRowID)
	return err
}
