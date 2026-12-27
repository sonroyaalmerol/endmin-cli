package segment

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

const (
	frameMagic = "EMSG"

	checksumAt   = len(frameMagic)
	kindAt       = checksumAt + 4
	flagsAt      = kindAt + 1
	rawLenAt     = flagsAt + 1
	compLenAt    = rawLenAt + 4
	headerBytes  = compLenAt + 4
	checksumFrom = kindAt

	MaxPayloadBytes    = 64 << 20
	maxCompressedBytes = MaxPayloadBytes + MaxPayloadBytes>>7
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

var (
	ErrTorn            = errors.New("segment: record is cut off")
	ErrCorrupt         = errors.New("segment: data does not match its checksum")
	ErrPayloadTooLarge = errors.New("segment: payload is too large")
)

type Record struct {
	Kind    byte
	Flags   byte
	Payload []byte
}

func appendFrame(dst []byte, kind, flags byte, payload []byte) ([]byte, error) {
	if len(payload) > MaxPayloadBytes {
		return dst, fmt.Errorf("%w: %d bytes, the limit is %d", ErrPayloadTooLarge, len(payload), MaxPayloadBytes)
	}
	encoder, err := takeEncoder()
	if err != nil {
		return dst, err
	}
	defer encoders.Put(encoder)
	start := len(dst)
	dst = append(dst, frameMagic...)
	dst = append(dst, 0, 0, 0, 0, kind, flags)
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(payload)))
	dst = append(dst, 0, 0, 0, 0)
	dst = encoder.EncodeAll(payload, dst)
	frame := dst[start:]
	binary.BigEndian.PutUint32(frame[compLenAt:], uint32(len(frame)-headerBytes))
	binary.BigEndian.PutUint32(frame[checksumAt:], crc32.Checksum(frame[checksumFrom:], castagnoli))
	return dst, nil
}

func readAt(source io.ReaderAt, into []byte, offset int64) error {
	n, err := source.ReadAt(into, offset)
	if n == len(into) {
		return nil
	}
	if errors.Is(err, io.EOF) {
		return ErrTorn
	}
	return err
}

func readFrame(source io.ReaderAt, offset int64, into *buffers) (Record, int64, error) {
	into.frame = resize(into.frame, headerBytes)
	if err := readAt(source, into.frame, offset); err != nil {
		return Record{}, 0, err
	}
	rawLen := binary.BigEndian.Uint32(into.frame[rawLenAt:])
	compLen := binary.BigEndian.Uint32(into.frame[compLenAt:])
	if string(into.frame[:checksumAt]) != frameMagic || rawLen > MaxPayloadBytes || compLen > maxCompressedBytes {
		return Record{}, 0, fmt.Errorf("%w: bad record header", ErrCorrupt)
	}
	size := headerBytes + int(compLen)
	header := into.frame
	into.frame = resize(into.frame, size)
	copy(into.frame, header)
	if err := readAt(source, into.frame[headerBytes:], offset+int64(headerBytes)); err != nil {
		return Record{}, 0, err
	}
	length := int64(size)
	if crc32.Checksum(into.frame[checksumFrom:], castagnoli) != binary.BigEndian.Uint32(into.frame[checksumAt:]) {
		return Record{}, length, ErrCorrupt
	}
	decoder, err := takeDecoder()
	if err != nil {
		return Record{}, length, err
	}
	defer decoders.Put(decoder)
	into.raw, err = decoder.DecodeAll(into.frame[headerBytes:], resize(into.raw, int(rawLen))[:0])
	if err != nil {
		return Record{}, length, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	if len(into.raw) != int(rawLen) {
		return Record{}, length, fmt.Errorf("%w: record holds %d bytes, its header says %d", ErrCorrupt, len(into.raw), rawLen)
	}
	return Record{Kind: into.frame[kindAt], Flags: into.frame[flagsAt], Payload: into.raw}, length, nil
}
