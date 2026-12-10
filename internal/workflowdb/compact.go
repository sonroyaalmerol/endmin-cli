package workflowdb

import (
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/filelock"
)

func (db *DB) Compact() (err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	unlock, err := filelock.Lock(db.path + ".lock")
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, unlock())
	}()
	if err := db.refresh(true); err != nil {
		return err
	}
	return db.compactLocked()
}

func (db *DB) compactLocked() error {
	tmp := db.path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	size, index, err := db.snapshot(file)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Join(err, removeFile(tmp))
	}
	if err := os.Rename(tmp, db.path); err != nil {
		return errors.Join(err, removeFile(tmp))
	}
	if err := syncDir(filepath.Dir(db.path)); err != nil {
		return err
	}
	return db.install(size, index)
}

func (db *DB) snapshot(file *os.File) (int64, map[string]map[string]entry, error) {
	buckets := make([]string, 0, len(db.index))
	for bucket := range db.index {
		buckets = append(buckets, bucket)
	}
	slices.Sort(buckets)
	index := make(map[string]map[string]entry, len(buckets))
	var buf []byte
	var offset int64
	for _, bucket := range buckets {
		keys := make([]string, 0, len(db.index[bucket]))
		for key := range db.index[bucket] {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			e := db.index[bucket][key]
			value := make([]byte, e.length)
			if _, err := db.file.ReadAt(value, e.off); err != nil {
				return 0, nil, err
			}
			valueOff := offset + int64(recordPrefix(bucket, key))
			buf = append(buf, encodeRecord(opPut, bucket, key, value)...)
			offset += int64(recordPrefix(bucket, key) + len(value))
			if index[bucket] == nil {
				index[bucket] = make(map[string]entry)
			}
			index[bucket][key] = entry{off: valueOff, length: len(value)}
		}
	}
	buf = append(buf, encodeRecord(opCommit, "", "", nil)...)
	offset += int64(recordPrefix("", ""))
	if _, err := file.WriteAt(buf, 0); err != nil {
		return 0, nil, err
	}
	if err := file.Truncate(offset); err != nil {
		return 0, nil, err
	}
	return offset, index, nil
}

func (db *DB) install(size int64, index map[string]map[string]entry) error {
	next, err := os.OpenFile(db.path, os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	info, err := next.Stat()
	if err != nil {
		return errors.Join(err, next.Close())
	}
	if err := db.file.Close(); err != nil {
		return errors.Join(err, next.Close())
	}
	db.file = next
	db.ident = info
	db.committed = size
	db.size = size
	db.index = index
	db.live = liveBytes(index)
	db.cache.reset()
	return nil
}

func removeFile(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func syncDir(dir string) (err error) {
	dirFile, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, dirFile.Close())
	}()
	return dirFile.Sync()
}
