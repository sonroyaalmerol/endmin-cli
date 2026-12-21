package partlog

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	// blockSize is what a block holds unpacked: what a read of one stream
	// unpacks at least.
	blockSize  = 64 << 10
	magic      = "EMPART01"
	footerSize = 4 + len(magic)
)

// ErrCorrupt says a part is not one, or is damaged.
var ErrCorrupt = errors.New("partlog: corrupt part")

type block struct {
	Stream string    `json:"stream,omitempty"`
	Offset int64     `json:"offset"`
	Size   int       `json:"size"`
	Rows   int       `json:"rows"`
	Newest time.Time `json:"newest"`
}

type partIndex struct {
	Source string  `json:"source"`
	Blocks []block `json:"blocks"`
}

// sourceID names the contents of a file that is no longer written to; "" is a
// file that is not there.
func sourceID(path string) (string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(info.Size(), 10) + "-" + strconv.FormatInt(info.ModTime().UnixNano(), 10), nil
}

type span struct {
	offset int64
	size   int
	at     time.Time
}

// writePart makes the part at path of the lines of from. Only the place of
// each line is held, not the lines.
func (l Log) writePart(path, from, id string) (err error) {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, in.Close)
	streams, err := l.spans(in)
	if err != nil {
		return err
	}
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(blockSize), zstd.WithLowerEncoderMem(true))
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, encoder.Close)
	staging := path + ".tmp"
	file, err := os.OpenFile(staging, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	out := bufio.NewWriter(file)
	if err := errors.Join(packStreams(out, in, encoder, streams, id), out.Flush(), file.Sync(), file.Close()); err != nil {
		return errors.Join(err, removeAll(staging))
	}
	if err := fileio.Replace(staging, path); err != nil {
		return errors.Join(err, removeAll(staging))
	}
	return fileio.SyncDir(l.dir)
}

func (l Log) spans(in io.Reader) (map[string][]span, error) {
	streams := map[string][]span{}
	lines := bufio.NewReaderSize(in, blockSize)
	var offset int64
	var long []byte
	for {
		line, err := lines.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, line...)
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(long) > 0 {
			long = append(long, line...)
			line = long
		}
		if text := bytes.TrimRight(line, "\r\n"); len(text) > 0 {
			stream, at := l.key(text)
			streams[stream] = append(streams[stream], span{offset: offset, size: len(text), at: at})
		}
		offset += int64(len(line))
		long = long[:0]
		if err != nil {
			return streams, nil
		}
	}
}

func packStreams(out io.Writer, in io.ReaderAt, encoder *zstd.Encoder, streams map[string][]span, id string) error {
	index := partIndex{Source: id}
	var raw, packed []byte
	var offset int64
	next := block{}
	flush := func() error {
		if next.Rows == 0 {
			return nil
		}
		packed = encoder.EncodeAll(raw, packed[:0])
		next.Offset, next.Size = offset, len(packed)
		index.Blocks = append(index.Blocks, next)
		offset += int64(len(packed))
		raw = raw[:0]
		_, err := out.Write(packed)
		return err
	}
	for _, stream := range slices.Sorted(maps.Keys(streams)) {
		next = block{Stream: stream}
		for _, line := range streams[stream] {
			start := len(raw)
			raw = slices.Grow(raw, line.size+1)[:start+line.size]
			if _, err := in.ReadAt(raw[start:], line.offset); err != nil {
				return err
			}
			raw = append(raw, '\n')
			next.Rows++
			if line.at.After(next.Newest) {
				next.Newest = line.at
			}
			if len(raw) >= blockSize {
				if err := flush(); err != nil {
					return err
				}
				next = block{Stream: stream}
			}
		}
		if err := flush(); err != nil {
			return err
		}
	}
	data, err := json.Marshal(index)
	if err != nil {
		return err
	}
	packed = encoder.EncodeAll(data, packed[:0])
	packed = binary.BigEndian.AppendUint32(packed, uint32(len(packed)))
	_, err = out.Write(append(packed, magic...))
	return err
}

func newDecoder() (*zstd.Decoder, error) {
	return zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
}

func readIndex(path string) (index partIndex, found bool, err error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return partIndex{}, false, nil
	}
	if err != nil {
		return partIndex{}, false, err
	}
	defer base.JoinErr(&err, file.Close)
	decoder, err := newDecoder()
	if err != nil {
		return partIndex{}, false, err
	}
	defer decoder.Close()
	index, err = loadIndex(file, decoder)
	return index, err == nil, err
}

func loadIndex(file *os.File, decoder *zstd.Decoder) (partIndex, error) {
	corrupt := func(err error) (partIndex, error) {
		return partIndex{}, errors.Join(fmt.Errorf("%w: %s", ErrCorrupt, file.Name()), err)
	}
	info, err := file.Stat()
	if err != nil {
		return partIndex{}, err
	}
	end := info.Size() - int64(footerSize)
	if end < 0 {
		return corrupt(nil)
	}
	footer := make([]byte, footerSize)
	if _, err := file.ReadAt(footer, end); err != nil {
		return partIndex{}, err
	}
	size := int64(binary.BigEndian.Uint32(footer))
	if string(footer[4:]) != magic || size > end {
		return corrupt(nil)
	}
	packed := make([]byte, size)
	if _, err := file.ReadAt(packed, end-size); err != nil {
		return partIndex{}, err
	}
	data, err := decoder.DecodeAll(packed, nil)
	if err != nil {
		return corrupt(err)
	}
	var index partIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return corrupt(err)
	}
	return index, nil
}

// readPart hands over the lines of the blocks q may select, and is what the
// part was made of; "" is a part that is not there.
func readPart(path string, q Query, each func(line []byte) error) (source string, err error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer base.JoinErr(&err, file.Close)
	decoder, err := newDecoder()
	if err != nil {
		return "", err
	}
	defer decoder.Close()
	index, err := loadIndex(file, decoder)
	if err != nil {
		return "", err
	}
	var packed, raw []byte
	for _, b := range index.Blocks {
		if q.Stream != "" && b.Stream != q.Stream || b.Newest.Before(q.Since) {
			continue
		}
		packed = slices.Grow(packed[:0], b.Size)[:b.Size]
		if _, err := file.ReadAt(packed, b.Offset); err != nil {
			return "", err
		}
		if raw, err = decoder.DecodeAll(packed, raw[:0]); err != nil {
			return "", errors.Join(fmt.Errorf("%w: %s", ErrCorrupt, path), err)
		}
		for line := range bytes.Lines(raw) {
			if err := each(bytes.TrimSuffix(line, []byte("\n"))); err != nil {
				return "", err
			}
		}
	}
	return index.Source, nil
}
