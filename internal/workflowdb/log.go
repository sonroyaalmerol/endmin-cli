package workflowdb

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
)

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
