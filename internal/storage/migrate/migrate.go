package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	settingsMigration      = "legacy:settings"
	memoryMigration        = "legacy:memory"
	workflowStoreMigration = "legacy:workflow-store"
	metricsMigration       = "legacy:metrics"
	sessionsMigration      = "legacy:sessions"
	runsMigration          = "legacy:runs"
	migrationVersion       = 1

	privatePerm   = 0o600
	lockSuffix    = ".lock"
	backupSuffix  = ".bak"
	stagingSuffix = ".migrating"
	walSuffix     = "-wal"
	shmSuffix     = "-shm"
)

var ErrRecordCount = errors.New("migrate: the database does not hold every legacy record")

type Entry struct {
	Bucket string
	Key    string
	Value  []byte
}

type Destination[R any] struct {
	Write func(tx *sql.Tx, record R) error
	Count func(tx *sql.Tx) (int, error)
}

type legacySource[R any] struct {
	name     string
	root     string
	locks    []string
	lockFile func(path string) (func() error, error)
	walk     func(each func(R) error) (files []string, err error)
}

func SettingsDB(ctx context.Context, path string) (_ bool, err error) {
	legacy, err := IsLegacyKV(path)
	if err != nil || !legacy {
		return false, err
	}
	unlock, err := fileio.Lock(path + lockSuffix)
	if err != nil {
		return false, err
	}
	release := sync.OnceValue(unlock)
	defer base.JoinErr(&err, release)
	legacy, err = IsLegacyKV(path)
	if err != nil || !legacy {
		return false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	backup := path + backupSuffix
	if err := fileio.WriteAtomic(backup, raw, privatePerm); err != nil {
		return false, fmt.Errorf("migrate: back up %s: %w", path, err)
	}
	staging := path + stagingSuffix
	if err := removeDatabase(staging); err != nil {
		return false, err
	}
	defer base.JoinErr(&err, func() error { return removeDatabase(staging) })
	if err := writeSettings(ctx, staging, decodeLegacyKV(raw)); err != nil {
		return false, fmt.Errorf("migrate: %s: %w", path, err)
	}
	if err := fileio.Replace(staging, path); err != nil {
		return false, err
	}
	if err := errors.Join(fileio.RestrictPerm(path, privatePerm), fileio.SyncDir(filepath.Dir(path))); err != nil {
		return false, err
	}
	if err := errors.Join(removeFiles(backup), release()); err != nil {
		return true, err
	}
	return true, removeFiles(path + lockSuffix)
}

func writeSettings(ctx context.Context, path string, legacy buckets) error {
	db, err := tier1.OpenSettingsSQLite(ctx, path, privatePerm)
	if err != nil {
		return err
	}
	err = db.UpdateTx(ctx, func(tx *tier1.Tx) error { return copyBuckets(tx, legacy) })
	if err == nil {
		err = db.Update(ctx, func(tx *sql.Tx) error { return markApplied(ctx, tx, settingsMigration) })
	}
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	info, err := os.Stat(path + walSuffix)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil && info.Size() > 0 {
		return fmt.Errorf("migrate: %s was not checkpointed", path)
	}
	return syncFile(path)
}

func copyBuckets(tx *tier1.Tx, legacy buckets) error {
	for bucket, entries := range legacy {
		for key, value := range entries {
			if err := tx.Put(bucket, key, value); err != nil {
				return err
			}
		}
		stored := 0
		if err := tx.Scan(bucket, "", func(string, []byte) error { stored++; return nil }); err != nil {
			return err
		}
		if stored != len(entries) {
			return fmt.Errorf("%w: bucket %s has %d of %d", ErrRecordCount, bucket, stored, len(entries))
		}
	}
	return nil
}

func MemoryDB(ctx context.Context, db *tier1.DB, path string, dest Destination[Entry]) (bool, error) {
	return importKV(ctx, db, memoryMigration, path, dest)
}

func WorkflowStoreDB(ctx context.Context, db *tier1.DB, path string, dest Destination[Entry]) (bool, error) {
	return importKV(ctx, db, workflowStoreMigration, path, dest)
}

func WorkflowStoreApplied(ctx context.Context, db *tier1.DB) (bool, error) {
	return committed(ctx, db, workflowStoreMigration)
}

func RunsApplied(ctx context.Context, db *tier1.DB) (bool, error) {
	return committed(ctx, db, runsMigration)
}

func PartlogMetricsApplied(ctx context.Context, db *tier1.DB) (bool, error) {
	return committed(ctx, db, metricsMigration)
}

func committed(ctx context.Context, db *tier1.DB, name string) (applied bool, err error) {
	err = db.View(ctx, func(tx *sql.Tx) (err error) {
		applied, err = isApplied(ctx, tx, name)
		return err
	})
	return applied, err
}

func PartlogMetrics(ctx context.Context, db *tier1.DB, dir string, dest Destination[[]byte]) (bool, error) {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return importLegacy(ctx, db, legacySource[[]byte]{
		name:     metricsMigration,
		root:     dir,
		locks:    []string{dir + lockSuffix},
		lockFile: fileio.Lock,
		walk: func(each func([]byte) error) ([]string, error) {
			return walkPartlog(dir, each)
		},
	}, dest)
}

func Sessions(ctx context.Context, db *tier1.DB, dir string, dest Destination[Session]) (bool, error) {
	journals, err := sessionJournals(dir)
	if err != nil || len(journals) == 0 {
		return false, err
	}
	locks := make([]string, len(journals))
	for i, journal := range journals {
		locks[i] = journal + lockSuffix
	}
	return importLegacy(ctx, db, legacySource[Session]{
		name:     sessionsMigration,
		root:     dir,
		locks:    locks,
		lockFile: fileio.TryLock,
		walk: func(each func(Session) error) ([]string, error) {
			return walkSessions(journals, each)
		},
	}, dest)
}

func Runs(ctx context.Context, db *tier1.DB, dir string, dest Destination[Run]) (bool, error) {
	return importLegacy(ctx, db, legacySource[Run]{
		name: runsMigration,
		root: dir,
		walk: func(each func(Run) error) ([]string, error) {
			return walkRuns(dir, each)
		},
	}, dest)
}

func importKV(ctx context.Context, db *tier1.DB, name, path string, dest Destination[Entry]) (bool, error) {
	legacy, err := IsLegacyKV(path)
	if err != nil || !legacy {
		return false, err
	}
	return importLegacy(ctx, db, legacySource[Entry]{
		name:     name,
		locks:    []string{path + lockSuffix},
		lockFile: fileio.Lock,
		walk: func(each func(Entry) error) ([]string, error) {
			stored, err := ReadLegacyKV(path)
			if err != nil {
				return nil, err
			}
			for _, bucket := range slices.Sorted(maps.Keys(stored)) {
				for _, key := range slices.Sorted(maps.Keys(stored[bucket])) {
					if err := each(Entry{Bucket: bucket, Key: key, Value: stored[bucket][key]}); err != nil {
						return nil, err
					}
				}
			}
			return []string{path}, nil
		},
	}, dest)
}

func importLegacy[R any](ctx context.Context, db *tier1.DB, source legacySource[R], dest Destination[R]) (_ bool, err error) {
	applied := false
	if err := db.View(ctx, func(tx *sql.Tx) (err error) {
		applied, err = isApplied(ctx, tx, source.name)
		return err
	}); err != nil {
		return false, fmt.Errorf("migrate: %s: %w", source.name, err)
	}
	if applied {
		return false, nil
	}
	release, err := lockAll(source.locks, source.lockFile)
	if err != nil {
		return false, fmt.Errorf("migrate: %s: %w", source.name, err)
	}
	defer base.JoinErr(&err, release)
	var files []string
	imported := false
	err = db.Update(ctx, func(tx *sql.Tx) error {
		imported = false
		done, err := isApplied(ctx, tx, source.name)
		if err != nil || done {
			return err
		}
		before, err := dest.Count(tx)
		if err != nil {
			return err
		}
		read := 0
		files, err = source.walk(func(record R) error {
			read++
			return dest.Write(tx, record)
		})
		if err != nil || len(files) == 0 {
			return err
		}
		after, err := dest.Count(tx)
		if err != nil {
			return err
		}
		if after-before != read {
			return fmt.Errorf("%w: stored %d of %d", ErrRecordCount, after-before, read)
		}
		imported = true
		return markApplied(ctx, tx, source.name)
	})
	if err != nil {
		return false, fmt.Errorf("migrate: %s: %w", source.name, err)
	}
	if !imported {
		return false, removeLocks(release, source.locks)
	}
	if err := errors.Join(syncFile(db.Path()+walSuffix), fileio.SyncDir(filepath.Dir(db.Path()))); err != nil {
		return true, err
	}
	if err := removeFiles(files...); err != nil {
		return true, err
	}
	if err := removeLocks(release, source.locks); err != nil {
		return true, err
	}
	if source.root == "" {
		return true, nil
	}
	return true, pruneEmptyDirs(source.root, files)
}

func isApplied(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM migrations WHERE schema = ? AND version = ?`, name, migrationVersion).Scan(&count)
	return count > 0, err
}

func markApplied(ctx context.Context, tx *sql.Tx, name string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO migrations (schema, version, applied_at) VALUES (?, ?, unixepoch())`, name, migrationVersion)
	return err
}

func lockAll(paths []string, lockFile func(string) (func() error, error)) (func() error, error) {
	var unlocks []func() error
	release := sync.OnceValue(func() error {
		var errs []error
		for _, unlock := range unlocks {
			errs = append(errs, unlock())
		}
		return errors.Join(errs...)
	})
	for _, path := range paths {
		unlock, err := lockFile(path)
		if err != nil {
			return nil, errors.Join(err, release())
		}
		unlocks = append(unlocks, unlock)
	}
	return release, nil
}

func removeLocks(release func() error, paths []string) error {
	if err := release(); err != nil {
		return err
	}
	return removeFiles(paths...)
}

func syncFile(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, privatePerm)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func removeDatabase(path string) error {
	return removeFiles(path, path+walSuffix, path+shmSuffix)
}

func removeFiles(paths ...string) error {
	var errs []error
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func pruneEmptyDirs(root string, files []string) error {
	root = filepath.Clean(root)
	dirs := []string{root}
	for _, file := range files {
		for dir := filepath.Dir(file); dir != root; dir = filepath.Dir(dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	slices.Reverse(dirs)
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			continue
		}
		if err := removeFiles(dir); err != nil {
			return err
		}
	}
	return nil
}
