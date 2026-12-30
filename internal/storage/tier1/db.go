package tier1

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	defaultPerm   = 0o600
	dirPerm       = 0o700
	maxOpenConns  = 4
	cacheSizeKiB  = -2000
	busyTimeoutMS = 5000
	mmapSizeBytes = 0
	// journalSizeBytes is what the write-ahead log keeps on disk once its
	// pages are in the database; without it the file stays at its largest.
	journalSizeBytes = 16 << 20

	compactMinBytes   = 64 << 20
	compactMinPercent = 30

	maxBusyRetries = 8
	busyRetryStart = 5 * time.Millisecond
	busyRetryLimit = 200 * time.Millisecond

	sqlitePrimaryMask = 0xff
	sqliteBusy        = 5
	sqliteLocked      = 6
)

var (
	databaseFileSuffixes = []string{"", "-wal", "-shm"}
	connectionPragmas    = []string{
		fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeoutMS),
		"PRAGMA foreign_keys=ON",
		fmt.Sprintf("PRAGMA cache_size=%d", cacheSizeKiB),
		fmt.Sprintf("PRAGMA mmap_size=%d", mmapSizeBytes),
		"PRAGMA synchronous=NORMAL",
		"PRAGMA journal_mode=WAL",
		fmt.Sprintf("PRAGMA journal_size_limit=%d", journalSizeBytes),
	}
)

type RootContext struct{}

func (RootContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (RootContext) Done() <-chan struct{}       { return nil }
func (RootContext) Err() error                  { return nil }
func (RootContext) Value(any) any               { return nil }

type Schema int

const (
	SchemaState Schema = iota + 1
	SchemaSettings
)

type DB struct {
	path    string
	sql     *sql.DB
	watcher *watcher
	schema  Schema
	writeMu sync.Mutex
}

var (
	configureOnce sync.Once
	configureErr  error
)

func prepareProcess() error {
	configureOnce.Do(func() {
		if err := configureProcess(); err != nil {
			configureErr = err
			return
		}
		sqlite.RegisterConnectionHook(applyPragmas)
	})
	return configureErr
}

func applyPragmas(conn sqlite.ExecQuerierContext, _ string) error {
	for _, pragma := range connectionPragmas {
		if _, err := conn.ExecContext(RootContext{}, pragma, nil); err != nil {
			return fmt.Errorf("tier1: %s: %w", pragma, err)
		}
	}
	if !fileio.Syncs() {
		_, err := conn.ExecContext(RootContext{}, "PRAGMA synchronous=OFF", nil)
		return err
	}
	return nil
}

func OpenSQLite(ctx context.Context, path string, perm os.FileMode) (*DB, error) {
	return OpenSQLiteSchema(ctx, path, perm, SchemaState)
}

func OpenSettingsSQLite(ctx context.Context, path string, perm os.FileMode) (*DB, error) {
	return OpenSQLiteSchema(ctx, path, perm, SchemaSettings)
}

func OpenSQLiteSchema(ctx context.Context, path string, perm os.FileMode, schema Schema) (_ *DB, err error) {
	ctx = contextOrRoot(ctx)
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("tier1: database path is required")
	}
	perm, err = normalizePerm(perm)
	if err != nil {
		return nil, err
	}
	if schema != SchemaState && schema != SchemaSettings {
		return nil, fmt.Errorf("tier1: unknown schema %d", schema)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("tier1: resolve %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), dirPerm); err != nil {
		return nil, fmt.Errorf("tier1: create directory for %s: %w", abs, err)
	}
	if err := ensurePrivateFile(abs, perm); err != nil {
		return nil, fmt.Errorf("tier1: create %s: %w", abs, err)
	}
	if err := prepareProcess(); err != nil {
		return nil, fmt.Errorf("tier1: configure sqlite: %w", err)
	}
	connector, err := sqlite.NewConnector(dsnFor(abs))
	if err != nil {
		return nil, fmt.Errorf("tier1: connector %s: %w", abs, err)
	}
	sqlDB := sql.OpenDB(connector)
	sqlDB.SetMaxOpenConns(maxOpenConns)
	sqlDB.SetMaxIdleConns(maxOpenConns)
	ready := false
	defer func() {
		if !ready {
			err = errors.Join(err, sqlDB.Close())
		}
	}()
	if err := retryBusy(ctx, func() error { return sqlDB.PingContext(ctx) }); err != nil {
		return nil, fmt.Errorf("tier1: connect %s: %w", abs, err)
	}
	db := &DB{path: abs, sql: sqlDB, schema: schema}
	if err := db.migrate(ctx); err != nil {
		return nil, fmt.Errorf("tier1: migrate %s: %w", abs, err)
	}
	if err := restrictDatabaseFiles(abs); err != nil {
		return nil, fmt.Errorf("tier1: restrict %s: %w", abs, err)
	}
	if db.watcher, err = openWatcher(ctx, connector); err != nil {
		return nil, err
	}
	ready = true
	return db, nil
}

type watcher struct {
	sql     *sql.DB
	version *sql.Stmt
}

func openWatcher(ctx context.Context, connector driver.Connector) (*watcher, error) {
	single := sql.OpenDB(connector)
	single.SetMaxOpenConns(1)
	version, err := single.PrepareContext(ctx, "PRAGMA data_version")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("tier1: watch for commits: %w", err), single.Close())
	}
	return &watcher{sql: single, version: version}, nil
}

func (w *watcher) close() error {
	return errors.Join(w.version.Close(), w.sql.Close())
}

func OpenSQLiteReadOnly(ctx context.Context, path string) (*DB, error) {
	ctx = contextOrRoot(ctx)
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("tier1: resolve %s: %w", path, err)
	}
	if err := prepareProcess(); err != nil {
		return nil, fmt.Errorf("tier1: configure sqlite: %w", err)
	}
	connector, err := sqlite.NewConnector(dsnFor(abs) + "?mode=rw&_pragma=query_only(1)")
	if err != nil {
		return nil, fmt.Errorf("tier1: connector %s: %w", abs, err)
	}
	sqlDB := sql.OpenDB(connector)
	sqlDB.SetMaxOpenConns(maxOpenConns)
	sqlDB.SetMaxIdleConns(maxOpenConns)
	if err := retryBusy(ctx, func() error { return sqlDB.PingContext(ctx) }); err != nil {
		return nil, errors.Join(fmt.Errorf("tier1: connect %s: %w", abs, err), sqlDB.Close())
	}
	watched, err := openWatcher(ctx, connector)
	if err != nil {
		return nil, errors.Join(err, sqlDB.Close())
	}
	db := &DB{path: abs, sql: sqlDB, watcher: watched, schema: SchemaState}
	if err := db.current(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("tier1: %s: %w", abs, err), db.Close())
	}
	return db, nil
}

func (db *DB) DataVersion(ctx context.Context) (version int64, err error) {
	err = db.watcher.version.QueryRowContext(contextOrRoot(ctx)).Scan(&version)
	return version, err
}

func normalizePerm(perm os.FileMode) (os.FileMode, error) {
	if perm == 0 {
		return defaultPerm, nil
	}
	if perm&defaultPerm != defaultPerm {
		return 0, errors.New("tier1: database permissions must keep the owner able to read and write")
	}
	return defaultPerm, nil
}

func (db *DB) Path() string {
	return db.path
}

func (db *DB) Close() error {
	if db == nil || db.sql == nil {
		return nil
	}
	return errors.Join(db.watcher.close(), db.sql.Close())
}

// Compact rewrites the database without its free pages once they are a large
// part of it, and returns how many bytes that gave back.
func (db *DB) Compact(ctx context.Context) (freed int64, err error) {
	ctx = contextOrRoot(ctx)
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	pages, free, size, err := db.pages(ctx)
	if err != nil || free*size < compactMinBytes || free*100 < pages*compactMinPercent {
		return 0, err
	}
	if err := retryBusy(ctx, func() error {
		_, err := db.sql.ExecContext(ctx, "VACUUM")
		return err
	}); err != nil {
		return 0, fmt.Errorf("tier1: vacuum: %w", err)
	}
	if _, err := db.sql.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return 0, fmt.Errorf("tier1: checkpoint: %w", err)
	}
	left, _, _, err := db.pages(ctx)
	return max(pages-left, 0) * size, err
}

func (db *DB) pages(ctx context.Context) (pages, free, size int64, err error) {
	err = db.sql.QueryRowContext(ctx, "SELECT page_count, freelist_count, page_size FROM pragma_page_count, pragma_freelist_count, pragma_page_size").Scan(&pages, &free, &size)
	if err != nil {
		err = fmt.Errorf("tier1: count pages: %w", err)
	}
	return pages, free, size, err
}

type txMode int

const (
	txRead txMode = iota
	txWrite
)

func (mode txMode) options() *sql.TxOptions {
	if mode == txRead {
		return &sql.TxOptions{ReadOnly: true}
	}
	return nil
}

func (db *DB) View(ctx context.Context, fn func(*sql.Tx) error) error {
	ctx = contextOrRoot(ctx)
	return db.runTx(ctx, txRead, fn)
}

func (db *DB) runTx(ctx context.Context, mode txMode, fn func(*sql.Tx) error) (err error) {
	tx, err := db.sql.BeginTx(ctx, mode.options())
	if err != nil {
		return fmt.Errorf("tier1: begin: %w", err)
	}
	defer func() {
		if rollbackErr := rollbackTx(tx); rollbackErr != nil {
			err = errors.Join(err, rollbackErr)
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if mode == txRead {
		return nil
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("tier1: commit: %w", err)
	}
	return nil
}

func (db *DB) Update(ctx context.Context, fn func(*sql.Tx) error) error {
	ctx = contextOrRoot(ctx)
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	return retryBusy(ctx, func() error {
		return db.runTx(ctx, txWrite, fn)
	})
}

func (db *DB) ViewTx(ctx context.Context, fn func(*Tx) error) error {
	ctx = contextOrRoot(ctx)
	return db.runTx(ctx, txRead, func(tx *sql.Tx) error {
		return fn(&Tx{ctx: ctx, tx: tx, schema: db.schema, mode: txRead})
	})
}

func (db *DB) UpdateTx(ctx context.Context, fn func(*Tx) error) error {
	ctx = contextOrRoot(ctx)
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	return retryBusy(ctx, func() error {
		return db.runTx(ctx, txWrite, func(tx *sql.Tx) error {
			return fn(&Tx{ctx: ctx, tx: tx, schema: db.schema, mode: txWrite})
		})
	})
}

func rollbackTx(tx *sql.Tx) error {
	err := tx.Rollback()
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

func retryBusy(ctx context.Context, fn func() error) error {
	err := fn()
	for attempt := range maxBusyRetries {
		if !isBusy(err) {
			return err
		}
		timer := time.NewTimer(base.Backoff(busyRetryStart, busyRetryLimit, attempt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(err, ctx.Err())
		case <-timer.C:
		}
		err = fn()
	}
	return err
}

func isBusy(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		code := sqliteErr.Code() & sqlitePrimaryMask
		return code == sqliteBusy || code == sqliteLocked
	}
	return false
}

func contextOrRoot(ctx context.Context) context.Context {
	if ctx == nil {
		return RootContext{}
	}
	return ctx
}

func dsnFor(path string) string {
	slashed := filepath.ToSlash(path)
	// Without a leading slash a Windows drive would be read as the URI's host.
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := url.URL{Scheme: "file", Path: slashed}
	return u.String()
}

func ensurePrivateFile(path string, perm os.FileMode) error {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, perm)
	if err != nil {
		return err
	}
	return errors.Join(file.Close(), fileio.RestrictPerm(path, perm))
}

func restrictDatabaseFiles(path string) error {
	var errs []error
	for _, suffix := range databaseFileSuffixes {
		target := path + suffix
		if _, err := os.Stat(target); errors.Is(err, fs.ErrNotExist) {
			if suffix != "" {
				errs = append(errs, fmt.Errorf("tier1: %s is missing after opening the database", target))
			}
			continue
		} else if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := fileio.RestrictPerm(target, defaultPerm); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
