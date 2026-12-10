package workflowdb

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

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
	for _, key := range tx.scanKeys(bucket, prefix) {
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

func (tx *Tx) scanKeys(bucket, prefix string) []string {
	set := make(map[string]struct{}, len(tx.db.index[bucket]))
	for key := range tx.db.index[bucket] {
		if strings.HasPrefix(key, prefix) {
			set[key] = struct{}{}
		}
	}
	for _, op := range tx.ops {
		if op.bucket != bucket || !strings.HasPrefix(op.key, prefix) {
			continue
		}
		if op.deleted {
			delete(set, op.key)
			continue
		}
		set[op.key] = struct{}{}
	}
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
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
