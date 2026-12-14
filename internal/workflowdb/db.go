package workflowdb

import (
	"bytes"
	"container/list"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/filelock"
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
	unlock, err := filelock.Lock(path + ".lock")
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
// lock, so a concurrent endmin-cli process can never expose a partial append or a
// half-written compaction file. db.mu must be held for writing.
func (db *DB) refreshLocked() (err error) {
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
