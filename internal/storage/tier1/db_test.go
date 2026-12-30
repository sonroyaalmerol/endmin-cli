package tier1

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"modernc.org/sqlite"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := OpenSQLite(context.Background(), path, defaultPerm)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return db
}

func openTestSettingsDB(t *testing.T) *DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.db")
	db, err := OpenSettingsSQLite(context.Background(), path, defaultPerm)
	if err != nil {
		t.Fatalf("OpenSettingsSQLite: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return db
}

func TestPragmasAppliedOnEveryConnection(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	conns := make([]*sql.Conn, 0, maxOpenConns)
	for range maxOpenConns {
		conn, err := db.sql.Conn(ctx)
		if err != nil {
			t.Fatalf("conn: %v", err)
		}
		conns = append(conns, conn)
	}
	defer func() {
		for _, conn := range conns {
			if err := conn.Close(); err != nil {
				t.Errorf("conn close: %v", err)
			}
		}
	}()
	for i, conn := range conns {
		if err := checkConnPragmas(conn); err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
	}
}

func TestCompactGivesFreePagesBackOnlyWhenTheyAreMany(t *testing.T) {
	db := openTestDB(t)
	ctx := t.Context()
	fill := func(key string, bytes int) {
		t.Helper()
		if err := db.Update(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO kv_state (bucket, key, value, updated_at) VALUES ('compact', ?, zeroblob(?), 0)`, key, bytes)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(key string) {
		t.Helper()
		if err := db.Update(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`DELETE FROM kv_state WHERE bucket = 'compact' AND key = ?`, key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	size := func(suffix string) int64 {
		t.Helper()
		info, err := os.Stat(db.Path() + suffix)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}

	fill("kept", 1<<20)
	fill("small", compactMinBytes/2)
	remove("small")
	if freed, err := db.Compact(ctx); err != nil || freed != 0 {
		t.Fatalf("Compact() = %d, %v below the limit, want nothing done", freed, err)
	}

	fill("large", compactMinBytes+1<<20)
	remove("large")
	freed, err := db.Compact(ctx)
	if err != nil || freed < compactMinBytes {
		t.Fatalf("Compact() = %d, %v, want at least %d bytes back", freed, err, compactMinBytes)
	}
	if got := size("") + size("-wal"); got > 4<<20 {
		t.Fatalf("the database holds %d bytes after Compact, want about the 1 MiB kept", got)
	}
	var kept int
	if err := db.View(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT length(value) FROM kv_state WHERE bucket = 'compact' AND key = 'kept'`).Scan(&kept)
	}); err != nil || kept != 1<<20 {
		t.Fatalf("the kept value holds %d bytes, %v", kept, err)
	}
}

func checkConnPragmas(conn *sql.Conn) error {
	var journalMode string
	var synchronous int
	if err := conn.QueryRowContext(context.Background(), `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		return fmt.Errorf("pragma journal_mode: %w", err)
	}
	if journalMode != "wal" {
		return fmt.Errorf("journal_mode = %q, want wal", journalMode)
	}
	if err := conn.QueryRowContext(context.Background(), `PRAGMA synchronous`).Scan(&synchronous); err != nil {
		return fmt.Errorf("pragma synchronous: %w", err)
	}
	if synchronous != 1 {
		return fmt.Errorf("synchronous = %d, want 1", synchronous)
	}
	var cacheSize int
	if err := conn.QueryRowContext(context.Background(), `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
		return fmt.Errorf("pragma cache_size: %w", err)
	}
	if cacheSize != cacheSizeKiB {
		return fmt.Errorf("cache_size = %d, want %d", cacheSize, cacheSizeKiB)
	}
	var mmapSize int
	if err := conn.QueryRowContext(context.Background(), `PRAGMA mmap_size`).Scan(&mmapSize); err != nil {
		return fmt.Errorf("pragma mmap_size: %w", err)
	}
	if mmapSize != mmapSizeBytes {
		return fmt.Errorf("mmap_size = %d, want %d", mmapSize, mmapSizeBytes)
	}
	var journalSize int
	if err := conn.QueryRowContext(context.Background(), `PRAGMA journal_size_limit`).Scan(&journalSize); err != nil {
		return fmt.Errorf("pragma journal_size_limit: %w", err)
	}
	if journalSize != journalSizeBytes {
		return fmt.Errorf("journal_size_limit = %d, want %d", journalSize, journalSizeBytes)
	}
	var busyTimeout int
	if err := conn.QueryRowContext(context.Background(), `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		return fmt.Errorf("pragma busy_timeout: %w", err)
	}
	if busyTimeout != busyTimeoutMS {
		return fmt.Errorf("busy_timeout = %d, want %d", busyTimeout, busyTimeoutMS)
	}
	var foreignKeys int
	if err := conn.QueryRowContext(context.Background(), `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		return fmt.Errorf("pragma foreign_keys: %w", err)
	}
	if foreignKeys != 1 {
		return fmt.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}
	return nil
}

func TestConnectionPragmasSetBusyTimeoutBeforeJournalMode(t *testing.T) {
	busyIndex, journalIndex := -1, -1
	for i, pragma := range connectionPragmas {
		if strings.HasPrefix(pragma, "PRAGMA busy_timeout=") {
			busyIndex = i
		}
		if pragma == "PRAGMA journal_mode=WAL" {
			journalIndex = i
		}
	}
	if busyIndex < 0 || journalIndex < 0 {
		t.Fatalf("connectionPragmas = %v, want both busy_timeout and journal_mode", connectionPragmas)
	}
	if busyIndex > journalIndex {
		t.Fatalf("busy_timeout at index %d, journal_mode at %d: busy_timeout must come first", busyIndex, journalIndex)
	}
}

func TestOpenSQLiteRejectsPermissionsWithoutOwnerReadAndWrite(t *testing.T) {
	for _, perm := range []os.FileMode{0o400, 0o200} {
		path := filepath.Join(t.TempDir(), "state.db")
		if _, err := OpenSQLite(context.Background(), path, perm); err == nil {
			t.Fatalf("OpenSQLite perm %#o succeeded, want an error requiring owner read and write", perm)
		}
	}
}

func TestOpenSQLiteRejectsUnknownSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if _, err := OpenSQLiteSchema(context.Background(), path, defaultPerm, Schema(99)); err == nil {
		t.Fatal("OpenSQLiteSchema schema 99 succeeded, want an error naming the unknown schema")
	}
}

func TestDatabaseFilesHavePrivatePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Chmod only toggles read-only on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	db, err := OpenSQLite(context.Background(), path, 0o644)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	if err := db.UpdateTx(context.Background(), func(tx *Tx) error {
		return tx.Put(bucketKVState, "k", []byte("v"))
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	for _, suffix := range databaseFileSuffixes {
		target := path + suffix
		info, err := os.Stat(target)
		if err != nil {
			t.Fatalf("stat %s: %v", target, err)
		}
		if info.Mode().Perm() != defaultPerm {
			t.Fatalf("%s mode = %#o, want %#o", target, info.Mode().Perm(), defaultPerm)
		}
	}
}

func TestOpeningAVersionOneDatabaseAddsWhatCameLater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	old, err := OpenSQLite(t.Context(), path, defaultPerm)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := old.Update(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DROP TABLE vector_entries; DROP INDEX stream_index_unmoved; DROP INDEX stream_index_metrics; ALTER TABLE stream_index DROP COLUMN payload; DELETE FROM migrations WHERE version > 1`)
		return err
	}); err != nil {
		t.Fatalf("return the database to version one: %v", err)
	}
	if err := old.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := OpenSQLiteReadOnly(t.Context(), path); !errors.Is(err, ErrOutdated) {
		t.Fatalf("read-only open = %v, want ErrOutdated", err)
	}

	upgraded, err := OpenSQLite(t.Context(), path, defaultPerm)
	if err != nil {
		t.Fatalf("open at the current version: %v", err)
	}
	t.Cleanup(func() {
		if err := upgraded.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})

	var rows int
	if err := upgraded.View(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT (SELECT COUNT(payload) FROM stream_index) + (SELECT COUNT(*) FROM vector_entries)`).Scan(&rows)
	}); err != nil {
		t.Fatalf("query the archive tables: %v, expected an upgraded database to have them", err)
	}
}

func TestUpgradingKeepsAColumnThatATableAlreadyHas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	old, err := OpenSQLite(t.Context(), path, defaultPerm)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	var recorded int64
	if err := old.Update(t.Context(), func(tx *sql.Tx) error {
		result, err := tx.Exec(`DELETE FROM migrations WHERE schema = 'state' AND version = 6`)
		if err != nil {
			return err
		}
		recorded, err = result.RowsAffected()
		return err
	}); err != nil {
		t.Fatalf("forget the column migration: %v", err)
	}
	if recorded != 1 {
		t.Fatalf("forgot %d migrations, want the one that adds the columns", recorded)
	}
	if err := old.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	upgraded, err := OpenSQLite(t.Context(), path, defaultPerm)
	if err != nil {
		t.Fatalf("open with the columns already there: %v, want the migration to leave them", err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatalf("close upgraded: %v", err)
	}
}

func TestSchemaMigrationIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	first, err := OpenSQLite(context.Background(), path, defaultPerm)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := first.UpdateTx(context.Background(), func(tx *Tx) error {
		return tx.Put(bucketKVState, "kept", []byte("value"))
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	second, err := OpenSQLite(context.Background(), path, defaultPerm)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Errorf("close second: %v", err)
		}
	}()
	var applied int
	if err := second.View(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT COUNT(*) FROM migrations WHERE schema = ?`, "state").Scan(&applied)
	}); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if want := len(currentMigrations(SchemaState)); applied != want {
		t.Fatalf("applied migrations = %d, want %d, one for each state version", applied, want)
	}
	var got []byte
	err = second.ViewTx(context.Background(), func(tx *Tx) error {
		raw, ok, err := tx.Get(bucketKVState, "kept")
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("kept is missing")
		}
		got = raw
		return nil
	})
	if err != nil {
		t.Fatalf("read kept: %v", err)
	}
	if !bytes.Equal(got, []byte("value")) {
		t.Fatalf("kept = %q, want value", got)
	}
}

func TestFTS5QueryFindsArtifactBody(t *testing.T) {
	db := openTestDB(t)
	err := db.UpdateTx(context.Background(), func(tx *Tx) error {
		_, err := tx.tx.ExecContext(tx.ctx, `INSERT INTO artifacts_fts (uri, title, body) VALUES (?, ?, ?)`, "artifact://repo/run1/execute/a.md", "Plan", "zero copy segment manifest")
		return err
	})
	if err != nil {
		t.Fatalf("index artifact: %v", err)
	}
	var found string
	err = db.View(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT uri FROM artifacts_fts WHERE artifacts_fts MATCH ?`, "manifest").Scan(&found)
	})
	if err != nil {
		t.Fatalf("fts query: %v", err)
	}
	if found != "artifact://repo/run1/execute/a.md" {
		t.Fatalf("fts match = %q, want artifact://repo/run1/execute/a.md", found)
	}
}

func TestStateKVPersistsNamespacedBuckets(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		if err := tx.Put("workflows", "run-1/state", []byte("running")); err != nil {
			return err
		}
		return tx.Put("workflows", "run-2/state", []byte("done"))
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	var got []byte
	if err := db.ViewTx(ctx, func(tx *Tx) error {
		raw, ok, err := tx.Get("workflows", "run-1/state")
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("run-1/state missing")
		}
		got = raw
		return nil
	}); err != nil {
		t.Fatalf("get: %v", err)
	}
	if string(got) != "running" {
		t.Fatalf("run-1/state = %q, want running", got)
	}
	var keys []string
	if err := db.ViewTx(ctx, func(tx *Tx) error {
		return tx.Scan("workflows", "run-1/", func(key string, value []byte) error {
			keys = append(keys, key+"="+string(value))
			return nil
		})
	}); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(keys) != 1 || keys[0] != "run-1/state=running" {
		t.Fatalf("scan keys = %v, want [run-1/state=running]", keys)
	}
}

func TestStateKVScanTreatsPrefixWildcardsLiterally(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		for _, key := range []string{"a%1", "a%2", "axb", "a_b", "aXb"} {
			if err := tx.Put(bucketKVState, key, []byte(key)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var percentKeys, underscoreKeys []string
	if err := db.ViewTx(ctx, func(tx *Tx) error {
		if err := tx.Scan(bucketKVState, "a%", func(key string, _ []byte) error {
			percentKeys = append(percentKeys, key)
			return nil
		}); err != nil {
			return err
		}
		return tx.Scan(bucketKVState, "a_", func(key string, _ []byte) error {
			underscoreKeys = append(underscoreKeys, key)
			return nil
		})
	}); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if strings.Join(percentKeys, ",") != "a%1,a%2" {
		t.Fatalf("a%% scan = %v, want [a%%1 a%%2]", percentKeys)
	}
	if strings.Join(underscoreKeys, ",") != "a_b" {
		t.Fatalf("a_ scan = %v, want [a_b]", underscoreKeys)
	}
}

func TestStateKVDeleteRemovesKey(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		return tx.Put(bucketKVState, "gone", []byte("value"))
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		return tx.Delete(bucketKVState, "gone")
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := db.ViewTx(ctx, func(tx *Tx) error {
		_, ok, err := tx.Get(bucketKVState, "gone")
		if err != nil {
			return err
		}
		if ok {
			return errors.New("gone still present after delete")
		}
		return nil
	}); err != nil {
		t.Fatalf("get: %v", err)
	}
}

func TestOpenSettingsSQLiteUsesDocsColumnName(t *testing.T) {
	db := openTestSettingsDB(t)
	ctx := context.Background()
	err := db.UpdateTx(ctx, func(tx *Tx) error {
		for _, bucket := range []string{bucketMeta, bucketValues, bucketSecrets, bucketDocs} {
			if err := tx.Put(bucket, "model", []byte(bucket)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("put across settings buckets: %v", err)
	}
	var docs []byte
	if err := db.ViewTx(ctx, func(tx *Tx) error {
		raw, ok, err := tx.Get(bucketDocs, "model")
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("docs/model missing")
		}
		docs = raw
		return nil
	}); err != nil {
		t.Fatalf("get docs: %v", err)
	}
	if string(docs) != bucketDocs {
		t.Fatalf("docs/model = %q, want %q", docs, bucketDocs)
	}
	var secretsKeys []string
	if err := db.ViewTx(ctx, func(tx *Tx) error {
		return tx.Scan(bucketSecrets, "mo", func(key string, value []byte) error {
			secretsKeys = append(secretsKeys, key+"="+string(value))
			return nil
		})
	}); err != nil {
		t.Fatalf("scan secrets: %v", err)
	}
	if len(secretsKeys) != 1 || secretsKeys[0] != "model="+bucketSecrets {
		t.Fatalf("secrets scan = %v, want [model=secrets]", secretsKeys)
	}
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		return tx.Delete(bucketDocs, "model")
	}); err != nil {
		t.Fatalf("delete docs: %v", err)
	}
}

func TestSettingsVersionIncrementsOnEverySettingsWrite(t *testing.T) {
	db := openTestSettingsDB(t)
	ctx := context.Background()
	start, err := db.Version(ctx)
	if err != nil {
		t.Fatalf("initial Version: %v", err)
	}
	if start != 0 {
		t.Fatalf("initial version = %d, want 0", start)
	}
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		return tx.Put(bucketValues, "default.model", []byte("foo/bar"))
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	afterPut, err := db.Version(ctx)
	if err != nil {
		t.Fatalf("Version after put: %v", err)
	}
	if afterPut != start+1 {
		t.Fatalf("version after put = %d, want %d", afterPut, start+1)
	}
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		return tx.Delete(bucketValues, "default.model")
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	afterDelete, err := db.Version(ctx)
	if err != nil {
		t.Fatalf("Version after delete: %v", err)
	}
	if afterDelete != afterPut+1 {
		t.Fatalf("version after delete = %d, want %d", afterDelete, afterPut+1)
	}
}

func TestStateSchemaVersionReportsSettingsOnly(t *testing.T) {
	db := openTestDB(t)
	if _, err := db.Version(context.Background()); err == nil {
		t.Fatal("state schema Version succeeded, want an error because the version counter lives in settings")
	}
}

func TestSettingsSchemaRejectsStateBucket(t *testing.T) {
	db := openTestSettingsDB(t)
	err := db.UpdateTx(context.Background(), func(tx *Tx) error {
		return tx.Put(bucketKVState, "k", []byte("v"))
	})
	if err == nil {
		t.Fatal("settings Put to kv_state succeeded, want an unknown bucket error")
	}
}

func TestWALConcurrentWritersShareCommits(t *testing.T) {
	db := openTestDB(t)
	if err := db.UpdateTx(context.Background(), func(tx *Tx) error {
		return tx.Put(bucketKVState, "counter", []byte("0"))
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	const (
		firstWriter  = "a"
		secondWriter = "b"
		writes       = 25
	)
	var wg sync.WaitGroup
	run := func(writer string) error {
		return db.UpdateTx(context.Background(), func(tx *Tx) error {
			raw, ok, err := tx.Get(bucketKVState, "counter")
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("counter missing")
			}
			var count int
			if _, err := fmt.Sscanf(string(raw), "%d", &count); err != nil {
				return err
			}
			count++
			if err := tx.Put(bucketKVState, "counter", []byte(fmt.Sprintf("%d", count))); err != nil {
				return err
			}
			return tx.Put(bucketKVState, "writer-"+writer, []byte(fmt.Sprintf("%d", count)))
		})
	}
	for _, writer := range []string{firstWriter, secondWriter} {
		wg.Go(func() {
			for range writes {
				if err := run(writer); err != nil {
					t.Errorf("writer %s: %v", writer, err)
					return
				}
			}
		})
	}
	wg.Wait()
	var counter []byte
	err := db.ViewTx(context.Background(), func(tx *Tx) error {
		raw, ok, err := tx.Get(bucketKVState, "counter")
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("counter missing after writes")
		}
		counter = raw
		return nil
	})
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	want := fmt.Sprintf("%d", 2*writes)
	if string(counter) != want {
		t.Fatalf("counter = %q, want %q", counter, want)
	}
}

func TestViewTxRejectsPutOnReadOnlyTransaction(t *testing.T) {
	db := openTestDB(t)
	err := db.ViewTx(context.Background(), func(tx *Tx) error {
		return tx.Put(bucketKVState, "blocked", []byte("v"))
	})
	if !errors.Is(err, ErrReadOnlyTx) {
		t.Fatalf("ViewTx Put error = %v, want ErrReadOnlyTx", err)
	}
}

func TestViewTxRejectsDeleteOnReadOnlyTransaction(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		return tx.Put(bucketKVState, "kept", []byte("v"))
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := db.ViewTx(ctx, func(tx *Tx) error {
		return tx.Delete(bucketKVState, "kept")
	})
	if !errors.Is(err, ErrReadOnlyTx) {
		t.Fatalf("ViewTx Delete error = %v, want ErrReadOnlyTx", err)
	}
	var raw []byte
	if err := db.ViewTx(ctx, func(tx *Tx) error {
		var ok bool
		var getErr error
		raw, ok, getErr = tx.Get(bucketKVState, "kept")
		if getErr != nil {
			return getErr
		}
		if !ok {
			return errors.New("kept is missing after a rejected read-only delete")
		}
		return nil
	}); err != nil {
		t.Fatalf("read kept: %v", err)
	}
	if string(raw) != "v" {
		t.Fatalf("kept = %q, want v", raw)
	}
}

func TestViewDoesNotPersistWrites(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	var execErr, viewErr error
	viewErr = db.View(ctx, func(tx *sql.Tx) error {
		_, execErr = tx.ExecContext(ctx, `INSERT INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, ?)`, bucketKVState, "view-write", []byte("v"), 1)
		return execErr
	})
	if execErr == nil && viewErr != nil {
		t.Fatalf("View returned %v after a successful statement, want nil", viewErr)
	}
	err := db.ViewTx(ctx, func(tx *Tx) error {
		_, ok, err := tx.Get(bucketKVState, "view-write")
		if err != nil {
			return err
		}
		if ok {
			return errors.New("view-write persisted after a View transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read view-write: %v", err)
	}
}

func TestViewTxDoesNotPersistRawWrites(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	var execErr, viewErr error
	viewErr = db.ViewTx(ctx, func(tx *Tx) error {
		_, execErr = tx.tx.ExecContext(ctx, `INSERT INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, ?)`, bucketKVState, "viewtx-write", []byte("v"), 1)
		return execErr
	})
	if execErr == nil && viewErr != nil {
		t.Fatalf("ViewTx returned %v after a successful statement, want nil", viewErr)
	}
	err := db.ViewTx(ctx, func(tx *Tx) error {
		_, ok, err := tx.Get(bucketKVState, "viewtx-write")
		if err != nil {
			return err
		}
		if ok {
			return errors.New("viewtx-write persisted after a ViewTx transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read viewtx-write: %v", err)
	}
}

func TestStateKVScanAllPrefixes(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		for _, key := range []string{"alpha", "beta", "gamma"} {
			if err := tx.Put(bucketKVState, key, []byte(key)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var all []string
	var aboveFF []string
	if err := db.ViewTx(ctx, func(tx *Tx) error {
		if err := tx.Scan(bucketKVState, "", func(key string, _ []byte) error {
			all = append(all, key)
			return nil
		}); err != nil {
			return err
		}
		return tx.Scan(bucketKVState, "\xff", func(key string, _ []byte) error {
			aboveFF = append(aboveFF, key)
			return nil
		})
	}); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if strings.Join(all, ",") != "alpha,beta,gamma" {
		t.Fatalf("unbounded state scan = %v, want [alpha beta gamma]", all)
	}
	if len(aboveFF) != 0 {
		t.Fatalf("state scan prefix 0xff = %v, want no keys", aboveFF)
	}
}

func TestSettingsKVScanAllPrefixesAcrossBuckets(t *testing.T) {
	db := openTestSettingsDB(t)
	ctx := context.Background()
	buckets := []string{bucketMeta, bucketValues, bucketSecrets, bucketDocs}
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		for _, bucket := range buckets {
			for _, key := range []string{"alpha", "beta"} {
				if err := tx.Put(bucket, key, []byte(bucket)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, bucket := range buckets {
		t.Run(bucket, func(t *testing.T) {
			var keys, aboveFF []string
			err := db.ViewTx(ctx, func(tx *Tx) error {
				if err := tx.Scan(bucket, "", func(key string, _ []byte) error {
					keys = append(keys, key)
					return nil
				}); err != nil {
					return err
				}
				return tx.Scan(bucket, "\xff", func(key string, _ []byte) error {
					aboveFF = append(aboveFF, key)
					return nil
				})
			})
			if err != nil {
				t.Fatalf("scan %s: %v", bucket, err)
			}
			if strings.Join(keys, ",") != "alpha,beta" {
				t.Fatalf("unbounded %s scan = %v, want [alpha beta]", bucket, keys)
			}
			if len(aboveFF) != 0 {
				t.Fatalf("%s scan prefix 0xff = %v, want no keys", bucket, aboveFF)
			}
		})
	}
}

func TestWALConcurrentReadersObserveLatestCommittedValue(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.UpdateTx(ctx, func(tx *Tx) error {
		return tx.Put(bucketKVState, "version", []byte("0"))
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	const writes = 20
	writeDone := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var observed [][]int
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(writeDone)
		for n := 1; n <= writes; n++ {
			err := db.UpdateTx(ctx, func(tx *Tx) error {
				return tx.Put(bucketKVState, "version", []byte(fmt.Sprintf("%d", n)))
			})
			if err != nil {
				t.Errorf("write %d: %v", n, err)
				return
			}
		}
	}()
	read := func() (int, error) {
		var n int
		err := db.ViewTx(ctx, func(tx *Tx) error {
			raw, ok, err := tx.Get(bucketKVState, "version")
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("version missing")
			}
			_, err = fmt.Sscanf(string(raw), "%d", &n)
			return err
		})
		return n, err
	}
	for range maxOpenConns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var seen []int
			for {
				select {
				case <-writeDone:
					n, err := read()
					if err != nil {
						t.Errorf("final read: %v", err)
						return
					}
					seen = append(seen, n)
					mu.Lock()
					observed = append(observed, seen)
					mu.Unlock()
					return
				default:
					n, err := read()
					if err != nil {
						t.Errorf("concurrent read: %v", err)
						return
					}
					seen = append(seen, n)
				}
			}
		}()
	}
	wg.Wait()
	if len(observed) != maxOpenConns {
		t.Fatalf("reader observations = %d, want %d", len(observed), maxOpenConns)
	}
	for i, seen := range observed {
		if !slices.IsSorted(seen) {
			t.Fatalf("reader %d observed %v, want monotonic non-decreasing values", i, seen)
		}
		if seen[len(seen)-1] != writes {
			t.Fatalf("reader %d last observed %d, want %d", i, seen[len(seen)-1], writes)
		}
	}
	var final []byte
	err := db.ViewTx(ctx, func(tx *Tx) error {
		raw, ok, err := tx.Get(bucketKVState, "version")
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("version missing after writes")
		}
		final = raw
		return nil
	})
	if err != nil {
		t.Fatalf("read final version: %v", err)
	}
	if string(final) != fmt.Sprintf("%d", writes) {
		t.Fatalf("final version = %q, want %d", final, writes)
	}
}

func TestRetryBusyRetriesBusyAndStops(t *testing.T) {
	db := openTestDB(t)
	busyErr := captureBusyError(t, db)
	attempts := 0
	err := retryBusy(context.Background(), func() error {
		attempts++
		if attempts == 1 {
			return busyErr
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retryBusy = %v, want nil after one retry", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	nonBusy := errors.New("not busy")
	attempts = 0
	err = retryBusy(context.Background(), func() error {
		attempts++
		return nonBusy
	})
	if !errors.Is(err, nonBusy) {
		t.Fatalf("retryBusy(non-busy) = %v, want %v", err, nonBusy)
	}
	if attempts != 1 {
		t.Fatalf("non-busy attempts = %d, want 1", attempts)
	}
}

func captureBusyError(t *testing.T, db *DB) error {
	t.Helper()
	var busyErr error
	err := db.Update(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(context.Background(), `INSERT INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, ?)`, bucketKVState, "lock", []byte("v"), 1); err != nil {
			return err
		}
		connector, err := sqlite.NewConnector(dsnFor(db.path))
		if err != nil {
			return err
		}
		other := sql.OpenDB(connector)
		defer func() {
			if err := other.Close(); err != nil {
				t.Errorf("close competing db: %v", err)
			}
		}()
		conn, err := other.Conn(context.Background())
		if err != nil {
			return err
		}
		defer func() {
			if err := conn.Close(); err != nil {
				t.Errorf("close competing conn: %v", err)
			}
		}()
		if _, err := conn.ExecContext(context.Background(), `PRAGMA busy_timeout=0`); err != nil {
			return err
		}
		_, busyErr = conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`)
		return nil
	})
	if err != nil {
		t.Fatalf("hold write lock: %v", err)
	}
	if busyErr == nil {
		t.Fatal("BEGIN IMMEDIATE on a competing connection succeeded, want SQLITE_BUSY")
	}
	if !isBusy(busyErr) {
		t.Fatalf("competing error %v is not classified busy", busyErr)
	}
	return busyErr
}

func TestRetryBusyStopsAtAttemptLimit(t *testing.T) {
	db := openTestDB(t)
	busyErr := captureBusyError(t, db)
	attempts := 0
	err := retryBusy(context.Background(), func() error {
		attempts++
		return busyErr
	})
	if !errors.Is(err, busyErr) {
		t.Fatalf("retryBusy = %v, want %v after exhausting retries", err, busyErr)
	}
	if attempts != maxBusyRetries+1 {
		t.Fatalf("attempts = %d, want %d", attempts, maxBusyRetries+1)
	}
}

func TestRetryBusyHonorsCanceledContext(t *testing.T) {
	db := openTestDB(t)
	busyErr := captureBusyError(t, db)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	attempts := 0
	err := retryBusy(ctx, func() error {
		attempts++
		return busyErr
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("retryBusy canceled context = %v, want context.Canceled", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 before honoring cancellation", attempts)
	}
}

func TestAReadOnlyDatabaseRefusesWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	writer, err := OpenSQLite(t.Context(), path, defaultPerm)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenSQLiteReadOnly(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	})
	err = reader.UpdateTx(t.Context(), func(tx *Tx) error { return tx.Put(bucketKVState, "key", []byte("value")) })
	if err == nil {
		t.Fatal("write succeeded; want a read-only database to refuse it")
	}
}

func BenchmarkKVGet(b *testing.B) {
	db, err := OpenSQLite(context.Background(), filepath.Join(b.TempDir(), "state.db"), defaultPerm)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Error(err)
		}
	})
	if err := db.UpdateTx(context.Background(), func(tx *Tx) error {
		return tx.Put(bucketKVState, "hot", []byte("value"))
	}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		err := db.ViewTx(context.Background(), func(tx *Tx) error {
			_, _, err := tx.Get(bucketKVState, "hot")
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkKVPut(b *testing.B) {
	db, err := OpenSQLite(context.Background(), filepath.Join(b.TempDir(), "state.db"), defaultPerm)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Error(err)
		}
	})
	value := []byte("value")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		err := db.UpdateTx(context.Background(), func(tx *Tx) error {
			return tx.Put(bucketKVState, "hot", value)
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestADatabasePathNeverBecomesTheURIHost(t *testing.T) {
	for path, want := range map[string]string{
		"C:/Users/a b/state.db": "file:///C:/Users/a%20b/state.db",
		"/home/a/state.db":      "file:///home/a/state.db",
	} {
		if got := dsnFor(path); got != want {
			t.Errorf("dsnFor(%q) = %q, want %q", path, got, want)
		}
	}
}
