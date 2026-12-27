package migrate

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"os"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	kvPut    byte = 1
	kvDelete byte = 2
	kvCommit byte = 3

	kvLenSize    = 4
	kvCRCSize    = 4
	kvHeaderSize = kvLenSize + kvCRCSize
	kvOpSize     = 1
	kvMinLength  = kvCRCSize + kvOpSize + int(kvBucketPrefix) + int(kvKeyPrefix)

	bitsPerByte = 8

	sqliteMagic = "SQLite format 3\x00"
)

var kvCRCTable = crc32.MakeTable(crc32.Castagnoli)

type prefixWidth int

const (
	kvBucketPrefix prefixWidth = 2
	kvKeyPrefix    prefixWidth = 4
)

type kvField struct {
	data []byte
	rest []byte
}

type buckets map[string]map[string][]byte

type kvRecord struct {
	op     byte
	bucket string
	key    string
	value  []byte
}

func IsLegacyKV(path string) (_ bool, err error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer base.JoinErr(&err, file.Close)
	head := make([]byte, len(sqliteMagic))
	n, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	return n > 0 && string(head[:n]) != sqliteMagic, nil
}

func ReadLegacyKV(path string) (map[string]map[string][]byte, error) {
	log, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return decodeLegacyKV(log), nil
}

func decodeLegacyKV(log []byte) buckets {
	stored := buckets{}
	var pending []kvRecord
	for {
		record, rest, ok := nextKVRecord(log)
		if !ok {
			return stored
		}
		log = rest
		if record.op != kvCommit {
			pending = append(pending, record)
			continue
		}
		for _, committed := range pending {
			stored.apply(committed)
		}
		pending = pending[:0]
	}
}

func nextKVRecord(log []byte) (kvRecord, []byte, bool) {
	if len(log) < kvHeaderSize {
		return kvRecord{}, nil, false
	}
	length := binary.BigEndian.Uint32(log)
	if length < uint32(kvMinLength) || uint64(length) > uint64(len(log)-kvLenSize) {
		return kvRecord{}, nil, false
	}
	end := kvLenSize + int(length)
	payload := log[kvHeaderSize:end:end]
	if crc32.Checksum(payload, kvCRCTable) != binary.BigEndian.Uint32(log[kvLenSize:]) {
		return kvRecord{}, nil, false
	}
	op := payload[0]
	bucket, whole := cutKVField(payload[kvOpSize:], kvBucketPrefix)
	if !whole || op < kvPut || op > kvCommit {
		return kvRecord{}, nil, false
	}
	key, whole := cutKVField(bucket.rest, kvKeyPrefix)
	if !whole {
		return kvRecord{}, nil, false
	}
	return kvRecord{op: op, bucket: string(bucket.data), key: string(key.data), value: key.rest}, log[end:], true
}

func cutKVField(payload []byte, width prefixWidth) (kvField, bool) {
	prefix := int(width)
	if len(payload) < prefix {
		return kvField{}, false
	}
	var size uint64
	for _, b := range payload[:prefix] {
		size = size<<bitsPerByte | uint64(b)
	}
	if size > uint64(len(payload)-prefix) {
		return kvField{}, false
	}
	end := prefix + int(size)
	return kvField{data: payload[prefix:end], rest: payload[end:]}, true
}

func (b buckets) apply(record kvRecord) {
	if record.op == kvDelete {
		delete(b[record.bucket], record.key)
		if len(b[record.bucket]) == 0 {
			delete(b, record.bucket)
		}
		return
	}
	if b[record.bucket] == nil {
		b[record.bucket] = map[string][]byte{}
	}
	b[record.bucket][record.key] = record.value
}
