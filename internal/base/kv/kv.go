// Package kv is an embedded key-value store: buckets of keys in one
// append-only file, shared by processes through a file lock.
package kv

import (
	"bytes"
	"container/list"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	cacheEntries   = 256
	compactSize    = int64(4) << 20
	cacheSeparator = "\x00"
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
	cache     *lru
	closed    bool
}

func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db := &DB{path: path, cache: newLRU(cacheEntries)}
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

func (db *DB) View(fn func(*Tx) error) error {
	db.mu.RLock()
	if db.closed {
		db.mu.RUnlock()
		return ErrClosed
	}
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
	tx := &Tx{db: db}
	err = fn(tx)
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
	db.cache.reset()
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
	data := make([]byte, info.Size())
	if len(data) > 0 {
		if _, err := file.ReadAt(data, 0); err != nil {
			return errors.Join(err, file.Close())
		}
	}
	db.index = make(map[string]map[string]entry)
	db.live = 0
	committed := db.scanRecords(data, 0, 0)
	size := info.Size()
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
	db.cache.reset()
	return nil
}

func (db *DB) replay(size int64, truncate bool) error {
	data := make([]byte, size-db.committed)
	if len(data) > 0 {
		if _, err := db.file.ReadAt(data, db.committed); err != nil {
			return err
		}
	}
	committed := db.scanRecords(data, db.committed, db.committed)
	if truncate && committed < size {
		if err := db.file.Truncate(committed); err != nil {
			return err
		}
		size = committed
	}
	db.committed = committed
	db.size = size
	db.cache.reset()
	return nil
}

func (db *DB) get(bucket, key string) ([]byte, bool, error) {
	ident := cacheKey(bucket, key)
	if value, ok := db.cache.get(ident); ok {
		return bytes.Clone(value), true, nil
	}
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
	db.cache.put(ident, value)
	return bytes.Clone(value), true, nil
}

func (db *DB) shouldCompact() bool {
	if db.committed <= compactSize {
		return false
	}
	return db.live*2 < db.committed
}

func cacheKey(bucket, key string) string {
	return bucket + cacheSeparator + key
}

type cacheItem struct {
	key   string
	value []byte
}

type lru struct {
	mu       sync.Mutex
	capacity int
	order    *list.List
	items    map[string]*list.Element
}

func newLRU(capacity int) *lru {
	return &lru{capacity: capacity, order: list.New(), items: make(map[string]*list.Element, capacity)}
}

func (c *lru) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	item, ok := el.Value.(*cacheItem)
	if !ok {
		return nil, false
	}
	return item.value, true
}

func (c *lru) put(key string, value []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		if item, ok := el.Value.(*cacheItem); ok {
			item.value = value
		}
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&cacheItem{key: key, value: value})
	if len(c.items) <= c.capacity {
		return
	}
	old := c.order.Back()
	if old == nil {
		return
	}
	if item, ok := old.Value.(*cacheItem); ok {
		delete(c.items, item.key)
	}
	c.order.Remove(old)
}

func (c *lru) remove(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return
	}
	delete(c.items, key)
	c.order.Remove(el)
}

func (c *lru) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order.Init()
	c.items = make(map[string]*list.Element, c.capacity)
}

func (db *DB) Compact() (err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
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
	buf := make([]byte, 0, max(db.live, 0)+int64(recordPrefix("", "")))
	var offset int64
	for _, rec := range records {
		value := make([]byte, rec.entry.length)
		if _, err := readAt(value, rec.entry.off); err != nil {
			return 0, nil, err
		}
		valueOff := offset + int64(recordPrefix(rec.bucket, rec.key))
		buf = append(buf, encodeRecord(opPut, rec.bucket, rec.key, value)...)
		offset += int64(recordPrefix(rec.bucket, rec.key) + len(value))
		if index[rec.bucket] == nil {
			index[rec.bucket] = make(map[string]entry)
		}
		index[rec.bucket][rec.key] = entry{off: valueOff, length: len(value)}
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
	value    []byte
	valueOff int64
	valueLen int
}

func recordPrefix(bucket, key string) int {
	return headerSize + 1 + 2 + len(bucket) + 4 + len(key)
}

func encodeRecord(op byte, bucket, key string, value []byte) []byte {
	payload := make([]byte, 0, minPayload+len(bucket)+len(key)+len(value))
	payload = append(payload, op)
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(bucket)))
	payload = append(payload, bucket...)
	payload = binary.BigEndian.AppendUint32(payload, uint32(len(key)))
	payload = append(payload, key...)
	payload = append(payload, value...)
	out := make([]byte, headerSize, headerSize+len(payload))
	binary.BigEndian.PutUint32(out[:lenSize], uint32(crcSize+len(payload)))
	binary.BigEndian.PutUint32(out[lenSize:headerSize], crc32.Checksum(payload, crcTable))
	return append(out, payload...)
}

func decodeRecord(data []byte, off int) (record, int, error) {
	if off < 0 || len(data)-off < headerSize {
		return record{}, 0, errCorrupt
	}
	length := int(binary.BigEndian.Uint32(data[off : off+lenSize]))
	if length < crcSize+minPayload || length > len(data)-off-lenSize {
		return record{}, 0, errCorrupt
	}
	body := data[off+lenSize : off+lenSize+length]
	payload := body[crcSize:]
	if crc32.Checksum(payload, crcTable) != binary.BigEndian.Uint32(body[:crcSize]) {
		return record{}, 0, errCorrupt
	}
	if len(payload) < minPayload {
		return record{}, 0, errCorrupt
	}
	bucketLen := int(binary.BigEndian.Uint16(payload[1:3]))
	if len(payload) < 3+bucketLen+4 {
		return record{}, 0, errCorrupt
	}
	bucket := string(payload[3 : 3+bucketLen])
	keyOff := 3 + bucketLen
	keyLen := int(binary.BigEndian.Uint32(payload[keyOff : keyOff+4]))
	if len(payload) < keyOff+4+keyLen {
		return record{}, 0, errCorrupt
	}
	key := string(payload[keyOff+4 : keyOff+4+keyLen])
	value := payload[keyOff+4+keyLen:]
	switch payload[0] {
	case opPut, opDelete, opCommit:
	default:
		return record{}, 0, errCorrupt
	}
	return record{
		op:       payload[0],
		bucket:   bucket,
		key:      key,
		value:    value,
		valueOff: int64(off + lenSize + crcSize + keyOff + 4 + keyLen),
		valueLen: len(value),
	}, off + lenSize + length, nil
}

func (db *DB) scanRecords(data []byte, base, committed int64) int64 {
	var pending []record
	off := 0
	for off < len(data) {
		rec, next, err := decodeRecord(data, off)
		if err != nil {
			break
		}
		if rec.op == opCommit {
			for _, item := range pending {
				db.apply(item)
			}
			pending = pending[:0]
			committed = base + int64(next)
		} else {
			rec.valueOff += base
			pending = append(pending, rec)
		}
		off = next
	}
	return committed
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
	value   []byte
	deleted bool
	off     int64
	length  int
}

func (tx *Tx) Get(bucket, key string) ([]byte, bool) {
	if op, ok := tx.ops[cacheKey(bucket, key)]; ok {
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
	tx.ops[cacheKey(bucket, key)] = &txOp{bucket: bucket, key: key, value: bytes.Clone(value)}
	return nil
}

func (tx *Tx) Delete(bucket, key string) error {
	if !tx.write {
		return ErrReadOnly
	}
	if err := checkKey(bucket, key, 0); err != nil {
		return err
	}
	tx.ops[cacheKey(bucket, key)] = &txOp{bucket: bucket, key: key, deleted: true}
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
			if op := tx.ops[cacheKey(bucket, key)]; op != nil && op.deleted {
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
	var buf []byte
	results := make([]writeResult, 0, len(ops))
	for _, op := range ops {
		prefix := int64(recordPrefix(op.bucket, op.key))
		if op.deleted {
			buf = append(buf, encodeRecord(opDelete, op.bucket, op.key, nil)...)
			results = append(results, writeResult{bucket: op.bucket, key: op.key, deleted: true})
			offset += prefix
			continue
		}
		buf = append(buf, encodeRecord(opPut, op.bucket, op.key, op.value)...)
		results = append(results, writeResult{
			bucket: op.bucket,
			key:    op.key,
			value:  op.value,
			off:    offset + prefix,
			length: len(op.value),
		})
		offset += prefix + int64(len(op.value))
	}
	buf = append(buf, encodeRecord(opCommit, "", "", nil)...)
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
			db.cache.remove(cacheKey(result.bucket, result.key))
			continue
		}
		db.apply(record{
			op:       opPut,
			bucket:   result.bucket,
			key:      result.key,
			valueOff: result.off,
			valueLen: result.length,
		})
		db.cache.put(cacheKey(result.bucket, result.key), result.value)
	}
	db.committed = offset
	db.size = offset
	if db.shouldCompact() {
		return db.compactLocked()
	}
	return nil
}
