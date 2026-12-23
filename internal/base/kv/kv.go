// Package kv is an embedded key-value store: buckets of keys in one
// append-only file, shared by processes through a file lock.
package kv

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	compactSize  = int64(4) << 20
	keySeparator = "\x00"
	copyBuffer   = 64 << 10
)

var (
	ErrClosed   = errors.New("workflowdb: closed")
	ErrReadOnly = errors.New("workflowdb: read-only transaction")
)

type DB struct {
	path      string
	mu        sync.RWMutex
	file      *os.File
	ident     os.FileInfo
	committed int64
	size      int64
	live      int64
	index     map[string]map[string]entry
	closed    bool
	readOnly  bool
}

func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db := &DB{path: path}
	unlock, err := fileio.Lock(path + ".lock")
	if err != nil {
		return nil, err
	}
	if err := db.sweepStale(); err != nil {
		return nil, errors.Join(err, unlock())
	}
	if err := db.reload(true); err != nil {
		return nil, errors.Join(err, unlock())
	}
	if err := unlock(); err != nil {
		return nil, err
	}
	return db, nil
}

func OpenReadOnly(path string) (*DB, error) {
	file, err := openDBFileReadOnly(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	db := &DB{path: path, file: file, ident: info, index: make(map[string]map[string]entry), readOnly: true}
	committed, err := db.scanRecords(file, 0, info.Size())
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	db.committed = committed
	db.size = committed
	return db, nil
}

func (db *DB) View(fn func(*Tx) error) error {
	db.mu.RLock()
	if db.closed {
		db.mu.RUnlock()
		return ErrClosed
	}
	if !db.readOnly {
		fresh, err := db.fresh()
		if err != nil {
			db.mu.RUnlock()
			return err
		}
		if !fresh {
			db.mu.RUnlock()
			db.mu.Lock()
			err = db.refreshLocked()
			db.mu.Unlock()
			if err != nil {
				return err
			}
			db.mu.RLock()
			if db.closed {
				db.mu.RUnlock()
				return ErrClosed
			}
		}
	}
	tx := &Tx{db: db}
	err := fn(tx)
	db.mu.RUnlock()
	if tx.err != nil {
		return tx.err
	}
	return err
}

func (db *DB) Update(fn func(*Tx) error) (err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	if db.readOnly {
		return ErrReadOnly
	}
	unlock, err := fileio.Lock(db.path + ".lock")
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, unlock())
	}()
	if err := db.refresh(true); err != nil {
		return err
	}
	tx := &Tx{db: db, write: true, ops: make(map[string]*txOp)}
	if err := fn(tx); err != nil {
		return err
	}
	if tx.err != nil {
		return tx.err
	}
	if len(tx.ops) == 0 {
		return nil
	}
	return db.commit(tx)
}

// refreshLocked reloads the database from disk while holding the cross-process
// lock, so a concurrent endmin process can never expose a partial append or a
// half-written compaction file. db.mu must be held for writing.
func (db *DB) refreshLocked() (err error) {
	if db.closed {
		return ErrClosed
	}
	unlock, err := fileio.Lock(db.path + ".lock")
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, unlock())
	}()
	return db.refresh(false)
}

func (db *DB) Close() (err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil
	}
	db.closed = true
	db.index = nil
	db.live = 0
	return db.file.Close()
}

func (db *DB) fresh() (bool, error) {
	info, err := os.Stat(db.path)
	if err != nil {
		return false, err
	}
	if db.ident == nil || !os.SameFile(info, db.ident) {
		return false, nil
	}
	return info.Size() == db.size, nil
}

func (db *DB) refresh(truncate bool) error {
	info, err := os.Stat(db.path)
	if err != nil {
		return err
	}
	if db.ident == nil || !os.SameFile(info, db.ident) {
		return db.reload(truncate)
	}
	if info.Size() < db.committed {
		return db.reload(truncate)
	}
	if info.Size() == db.size && (!truncate || db.size == db.committed) {
		return nil
	}
	return db.replay(info.Size(), truncate)
}

func (db *DB) reload(truncate bool) error {
	file, err := openDBFile(db.path)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return errors.Join(err, file.Close())
	}
	size := info.Size()
	index, live := db.index, db.live
	db.index, db.live = make(map[string]map[string]entry), 0
	committed, err := db.scanRecords(file, 0, size)
	if err != nil {
		db.index, db.live = index, live
		return errors.Join(err, file.Close())
	}
	if truncate && committed < size {
		if err := file.Truncate(committed); err != nil {
			return errors.Join(err, file.Close())
		}
		size = committed
	}
	if db.file != nil {
		if err := db.file.Close(); err != nil {
			return errors.Join(err, file.Close())
		}
	}
	db.file = file
	db.ident = info
	db.committed = committed
	db.size = size
	return nil
}

func (db *DB) replay(size int64, truncate bool) error {
	committed, err := db.scanRecords(db.file, db.committed, size)
	if err != nil {
		db.ident = nil // some of it is applied, so the next refresh reloads
		return err
	}
	if truncate && committed < size {
		if err := db.file.Truncate(committed); err != nil {
			return err
		}
		size = committed
	}
	db.committed = committed
	db.size = size
	return nil
}

func (db *DB) get(bucket, key string) ([]byte, bool, error) {
	keys, ok := db.index[bucket]
	if !ok {
		return nil, false, nil
	}
	e, ok := keys[key]
	if !ok {
		return nil, false, nil
	}
	value := make([]byte, e.length)
	if _, err := db.file.ReadAt(value, e.off); err != nil {
		return nil, false, err
	}
	return value, true, nil
}

func (db *DB) shouldCompact() bool {
	if db.committed <= compactSize {
		return false
	}
	return db.live*2 < db.committed
}

func opKey(bucket, key string) string {
	return bucket + keySeparator + key
}

func (db *DB) Compact() (err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	if db.readOnly {
		return ErrReadOnly
	}
	unlock, err := fileio.Lock(db.path + ".lock")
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

// DropBuckets deletes whole buckets and the space they take.
func (db *DB) DropBuckets(names ...string) (err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	if db.readOnly {
		return ErrReadOnly
	}
	unlock, err := fileio.Lock(db.path + ".lock")
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, unlock())
	}()
	if err := db.refresh(true); err != nil {
		return err
	}
	found := false
	for _, name := range names {
		if _, ok := db.index[name]; ok {
			delete(db.index, name)
			found = true
		}
	}
	if !found {
		return nil
	}
	return db.compactLocked()
}

func (db *DB) compactLocked() error {
	compactPath := db.path + ".tmp"
	file, err := os.OpenFile(compactPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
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
		return errors.Join(err, removeFile(compactPath))
	}
	if err := db.installFile(compactPath); err != nil {
		return errors.Join(err, removeFile(compactPath))
	}
	if err := fileio.SyncDir(filepath.Dir(db.path)); err != nil {
		return err
	}
	return db.install(size, index)
}

// snapshotRecord is one live value waiting to be copied out of the log.
type snapshotRecord struct {
	bucket string
	key    string
	entry  entry
}

func (db *DB) snapshot(file *os.File) (int64, map[string]map[string]entry, error) {
	return db.snapshotFrom(file, db.file.ReadAt)
}

// snapshotFrom writes every live record to file in ascending source-offset
// order, reading through readAt so a test can observe the access pattern.
func (db *DB) snapshotFrom(file *os.File, readAt func([]byte, int64) (int, error)) (int64, map[string]map[string]entry, error) {
	records := make([]snapshotRecord, 0, len(db.index))
	for bucket, keys := range db.index {
		for key, e := range keys {
			records = append(records, snapshotRecord{bucket: bucket, key: key, entry: e})
		}
	}
	// Sort by the on-disk offset so the source reads run in file order.
	// Compaction runs on HDDs with very weak random IOPS, where every seek
	// costs milliseconds: one ascending sweep with the OS readahead is far
	// cheaper than seeking back and forth per key. Bucket and key only
	// tie-break, which keeps the output deterministic.
	slices.SortFunc(records, func(a, b snapshotRecord) int {
		if a.entry.off != b.entry.off {
			if a.entry.off < b.entry.off {
				return -1
			}
			return 1
		}
		if a.bucket != b.bucket {
			return strings.Compare(a.bucket, b.bucket)
		}
		return strings.Compare(a.key, b.key)
	})
	index := make(map[string]map[string]entry, len(db.index))
	out := bufio.NewWriterSize(file, copyBuffer)
	var prefix, value []byte
	var offset int64
	for _, rec := range records {
		value = slices.Grow(value[:0], rec.entry.length)[:rec.entry.length]
		if _, err := readAt(value, rec.entry.off); err != nil {
			return 0, nil, err
		}
		valueOff := offset + int64(recordPrefix(rec.bucket, rec.key))
		prefix = appendPrefix(prefix[:0], opPut, rec.bucket, rec.key, value)
		if _, err := out.Write(prefix); err != nil {
			return 0, nil, err
		}
		if _, err := out.Write(value); err != nil {
			return 0, nil, err
		}
		offset += int64(recordPrefix(rec.bucket, rec.key) + len(value))
		if index[rec.bucket] == nil {
			index[rec.bucket] = make(map[string]entry)
		}
		index[rec.bucket][rec.key] = entry{off: valueOff, length: len(value)}
	}
	if _, err := out.Write(appendPrefix(prefix[:0], opCommit, "", "", nil)); err != nil {
		return 0, nil, err
	}
	offset += int64(recordPrefix("", ""))
	if err := out.Flush(); err != nil {
		return 0, nil, err
	}
	if err := file.Truncate(offset); err != nil {
		return 0, nil, err
	}
	return offset, index, nil
}

func (db *DB) install(size int64, index map[string]map[string]entry) error {
	next, err := openDBFile(db.path)
	if err != nil {
		return err
	}
	info, err := next.Stat()
	if err != nil {
		return errors.Join(err, next.Close())
	}
	if db.file != nil {
		if err := db.file.Close(); err != nil {
			return errors.Join(err, next.Close())
		}
	}
	db.file = next
	db.ident = info
	db.committed = size
	db.size = size
	db.index = index
	db.live = liveBytes(index)
	return nil
}

func removeFile(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

const (
	opPut    byte = 1
	opDelete byte = 2
	opCommit byte = 3
)

const (
	lenSize    = 4
	crcSize    = 4
	headerSize = lenSize + crcSize
	minPayload = 1 + 2 + 4
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

var errCorrupt = errors.New("workflowdb: corrupt record")

type entry struct {
	off    int64
	length int
}

type record struct {
	op       byte
	bucket   string
	key      string
	valueOff int64
	valueLen int
}

func recordPrefix(bucket, key string) int {
	return headerSize + 1 + 2 + len(bucket) + 4 + len(key)
}

// appendPrefix appends all of a record but its value, which goes right after it.
func appendPrefix(dst []byte, op byte, bucket, key string, value []byte) []byte {
	start := len(dst)
	dst = append(dst, make([]byte, headerSize)...)
	dst = append(dst, op)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(bucket)))
	dst = append(dst, bucket...)
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(key)))
	dst = append(dst, key...)
	header, payload := dst[start:start+headerSize], dst[start+headerSize:]
	binary.BigEndian.PutUint32(header, uint32(crcSize+len(payload)+len(value)))
	binary.BigEndian.PutUint32(header[lenSize:], crc32.Update(crc32.Checksum(payload, crcTable), crcTable, value))
	return dst
}

// scanner reads records one after another, never holding a value.
type scanner struct {
	in     *bufio.Reader
	off    int64
	end    int64
	sum    uint32
	left   int
	head   []byte
	bucket string
}

// take is the next n bytes of the record, valid until the next call.
func (s *scanner) take(n int) ([]byte, error) {
	if n > s.left {
		return nil, errCorrupt
	}
	s.head = slices.Grow(s.head[:0], n)[:n]
	if _, err := io.ReadFull(s.in, s.head); err != nil {
		return nil, err
	}
	s.sum = crc32.Update(s.sum, crcTable, s.head)
	s.left -= n
	return s.head, nil
}

// skip checks the rest of the record without keeping it.
func (s *scanner) skip() error {
	for s.left > 0 {
		part, err := s.in.Peek(min(s.left, s.in.Size()))
		if err != nil {
			return err
		}
		s.sum = crc32.Update(s.sum, crcTable, part)
		s.left -= len(part)
		if _, err := s.in.Discard(len(part)); err != nil {
			return err
		}
	}
	return nil
}

func (s *scanner) next() (record, error) {
	if s.end-s.off < headerSize {
		return record{}, errCorrupt
	}
	s.left = headerSize
	header, err := s.take(headerSize)
	if err != nil {
		return record{}, err
	}
	length, sum := int64(binary.BigEndian.Uint32(header)), binary.BigEndian.Uint32(header[lenSize:])
	if length < crcSize+minPayload || length > s.end-s.off-lenSize {
		return record{}, errCorrupt
	}
	s.sum, s.left = 0, int(length-crcSize)
	var rec record
	part, err := s.take(1 + 2)
	if err != nil {
		return record{}, err
	}
	rec.op = part[0]
	if part, err = s.take(int(binary.BigEndian.Uint16(part[1:]))); err != nil {
		return record{}, err
	}
	if string(part) != s.bucket {
		s.bucket = string(part)
	}
	rec.bucket = s.bucket
	if part, err = s.take(4); err != nil {
		return record{}, err
	}
	if part, err = s.take(int(binary.BigEndian.Uint32(part))); err != nil {
		return record{}, err
	}
	rec.key = string(part)
	rec.valueLen = s.left
	s.off += lenSize + length
	rec.valueOff = s.off - int64(s.left)
	if err := s.skip(); err != nil {
		return record{}, err
	}
	if s.sum != sum || rec.op < opPut || rec.op > opCommit {
		return record{}, errCorrupt
	}
	return rec, nil
}

// scanRecords applies the transactions of file from one offset to another, and
// is where the last whole one ends.
func (db *DB) scanRecords(file io.ReaderAt, from, to int64) (int64, error) {
	s := scanner{in: bufio.NewReaderSize(io.NewSectionReader(file, from, to-from), copyBuffer), off: from, end: to}
	var pending []record
	committed := from
	for s.off < to {
		rec, err := s.next()
		if errors.Is(err, errCorrupt) {
			break
		}
		if err != nil {
			return 0, err
		}
		if rec.op != opCommit {
			pending = append(pending, rec)
			continue
		}
		for _, item := range pending {
			db.apply(item)
		}
		pending = pending[:0]
		committed = s.off
	}
	return committed, nil
}

func (db *DB) apply(rec record) {
	if rec.op == opDelete {
		bucket, ok := db.index[rec.bucket]
		if !ok {
			return
		}
		if e, ok := bucket[rec.key]; ok {
			db.live -= int64(recordPrefix(rec.bucket, rec.key) + e.length)
			delete(bucket, rec.key)
		}
		if len(bucket) == 0 {
			delete(db.index, rec.bucket)
		}
		return
	}
	bucket, ok := db.index[rec.bucket]
	if !ok {
		bucket = make(map[string]entry)
		db.index[rec.bucket] = bucket
	}
	if old, ok := bucket[rec.key]; ok {
		db.live -= int64(recordPrefix(rec.bucket, rec.key) + old.length)
	}
	bucket[rec.key] = entry{off: rec.valueOff, length: rec.valueLen}
	db.live += int64(recordPrefix(rec.bucket, rec.key) + rec.valueLen)
}

func liveBytes(index map[string]map[string]entry) int64 {
	var live int64
	for bucket, keys := range index {
		for key, e := range keys {
			live += int64(recordPrefix(bucket, key) + e.length)
		}
	}
	return live
}

const (
	maxBucketLen = 1<<16 - 1
	maxKeyLen    = 1<<31 - 1
	maxValueLen  = 1<<31 - 1
)

type txOp struct {
	bucket  string
	key     string
	value   []byte
	deleted bool
}

type Tx struct {
	db    *DB
	write bool
	ops   map[string]*txOp
	err   error
}

type writeResult struct {
	bucket  string
	key     string
	deleted bool
	off     int64
	length  int
}

// Version names a state of the database: two that are equal hold the same.
type Version struct {
	file      os.FileInfo // another one after each reload and compaction
	committed int64
}

// Version is the state the transaction started from.
func (tx *Tx) Version() Version { return Version{file: tx.db.ident, committed: tx.db.committed} }

func (tx *Tx) Get(bucket, key string) ([]byte, bool) {
	if op, ok := tx.ops[opKey(bucket, key)]; ok {
		if op.deleted {
			return nil, false
		}
		return bytes.Clone(op.value), true
	}
	value, ok, err := tx.db.get(bucket, key)
	if err != nil {
		tx.fail(err)
		return nil, false
	}
	return value, ok
}

func (tx *Tx) Put(bucket, key string, value []byte) error {
	if !tx.write {
		return ErrReadOnly
	}
	if err := checkKey(bucket, key, len(value)); err != nil {
		return err
	}
	tx.ops[opKey(bucket, key)] = &txOp{bucket: bucket, key: key, value: bytes.Clone(value)}
	return nil
}

func (tx *Tx) Delete(bucket, key string) error {
	if !tx.write {
		return ErrReadOnly
	}
	if err := checkKey(bucket, key, 0); err != nil {
		return err
	}
	tx.ops[opKey(bucket, key)] = &txOp{bucket: bucket, key: key, deleted: true}
	return nil
}

func (tx *Tx) Scan(bucket, prefix string, fn func(key string, value []byte) error) error {
	for _, key := range tx.Keys(bucket, prefix) {
		value, ok := tx.Get(bucket, key)
		if !ok {
			if tx.err != nil {
				return tx.err
			}
			continue
		}
		if err := fn(key, value); err != nil {
			return err
		}
	}
	return tx.err
}

func (tx *Tx) fail(err error) {
	if tx.err == nil {
		tx.err = err
	}
}

// Has says whether anything is stored in bucket, pending writes aside.
func (tx *Tx) Has(bucket string) bool { return len(tx.db.index[bucket]) > 0 }

// Keys returns a sorted snapshot including pending writes, without reading values.
func (tx *Tx) Keys(bucket, prefix string) []string {
	return tx.matchingKeys(bucket, func(k string) bool { return strings.HasPrefix(k, prefix) })
}

// RangeKeys returns the keys from start (inclusive) to end (exclusive).
func (tx *Tx) RangeKeys(bucket, start, end string) []string {
	return tx.matchingKeys(bucket, func(k string) bool { return k >= start && k < end })
}

func (tx *Tx) matchingKeys(bucket string, matches func(string) bool) []string {
	var keys []string
	index := tx.db.index[bucket]
	for key := range index {
		if !matches(key) {
			continue
		}
		if len(tx.ops) > 0 {
			if op := tx.ops[opKey(bucket, key)]; op != nil && op.deleted {
				continue
			}
		}
		keys = append(keys, key)
	}
	for _, op := range tx.ops {
		if op.bucket == bucket && !op.deleted && matches(op.key) {
			if _, exists := index[op.key]; !exists {
				keys = append(keys, op.key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

func checkKey(bucket, key string, valueLen int) error {
	if len(bucket) > maxBucketLen {
		return fmt.Errorf("workflowdb: bucket %q too long", bucket)
	}
	if len(key) > maxKeyLen {
		return fmt.Errorf("workflowdb: key %q too long", key)
	}
	if valueLen > maxValueLen {
		return fmt.Errorf("workflowdb: value for %q too large", key)
	}
	return nil
}

func compareOp(a, b *txOp) int {
	if a.bucket != b.bucket {
		return strings.Compare(a.bucket, b.bucket)
	}
	return strings.Compare(a.key, b.key)
}

func (db *DB) commit(tx *Tx) error {
	ops := make([]*txOp, 0, len(tx.ops))
	for _, op := range tx.ops {
		ops = append(ops, op)
	}
	slices.SortFunc(ops, compareOp)
	base := db.committed
	offset := base
	size := recordPrefix("", "")
	for _, op := range ops {
		size += recordPrefix(op.bucket, op.key) + len(op.value)
	}
	buf := make([]byte, 0, size)
	results := make([]writeResult, 0, len(ops))
	for _, op := range ops {
		prefix := int64(recordPrefix(op.bucket, op.key))
		if op.deleted {
			buf = appendPrefix(buf, opDelete, op.bucket, op.key, nil)
			results = append(results, writeResult{bucket: op.bucket, key: op.key, deleted: true})
			offset += prefix
			continue
		}
		buf = append(appendPrefix(buf, opPut, op.bucket, op.key, op.value), op.value...)
		results = append(results, writeResult{
			bucket: op.bucket,
			key:    op.key,
			off:    offset + prefix,
			length: len(op.value),
		})
		offset += prefix + int64(len(op.value))
	}
	buf = appendPrefix(buf, opCommit, "", "", nil)
	offset += int64(recordPrefix("", ""))
	if _, err := db.file.WriteAt(buf, base); err != nil {
		return err
	}
	if err := db.file.Truncate(offset); err != nil {
		return err
	}
	if err := db.file.Sync(); err != nil {
		return err
	}
	for _, result := range results {
		if result.deleted {
			db.apply(record{op: opDelete, bucket: result.bucket, key: result.key})
			continue
		}
		db.apply(record{
			op:       opPut,
			bucket:   result.bucket,
			key:      result.key,
			valueOff: result.off,
			valueLen: result.length,
		})
	}
	db.committed = offset
	db.size = offset
	if db.shouldCompact() {
		return db.compactLocked()
	}
	return nil
}
