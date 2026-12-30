// Package packed compresses the payloads that are kept as rows.
package packed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	// MaxBytes bounds one payload.
	MaxBytes = 64 << 20

	windowBytes        = 1 << 20
	decoderWindowBytes = 4 << 20
)

var (
	ErrCorrupt  = errors.New("packed: a payload is damaged or missing")
	ErrTooLarge = errors.New("packed: payload is too large")
)

var encoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithWindowSize(windowBytes), zstd.WithLowerEncoderMem(true), zstd.WithEncoderConcurrency(1))
})

var decoder = sync.OnceValues(func() (*zstd.Decoder, error) {
	return zstd.NewReader(nil, zstd.WithDecoderMaxWindow(decoderWindowBytes), zstd.WithDecoderMaxMemory(MaxBytes))
})

// Pack is payload compressed, with a checksum.
func Pack(payload []byte) ([]byte, error) {
	if len(payload) > MaxBytes {
		return nil, fmt.Errorf("%w: %d bytes, the limit is %d", ErrTooLarge, len(payload), MaxBytes)
	}
	z, err := encoder()
	if err != nil {
		return nil, err
	}
	return z.EncodeAll(payload, nil), nil
}

// Unpack appends the payload that Pack was given to into.
func Unpack(into, packed []byte) ([]byte, error) {
	z, err := decoder()
	if err != nil {
		return into, err
	}
	if len(packed) == 0 {
		return into, ErrCorrupt
	}
	out, err := z.DecodeAll(packed, into)
	if err != nil {
		return into, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	return out, nil
}

// Each unpacks the first column of every row of a query. The payload is only
// lent to visit, which gets an error for a row that does not unpack.
func Each(ctx context.Context, tx *sql.Tx, visit func([]byte, error) error, query string, args ...any) (err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var row sql.RawBytes
	var payload []byte
	for rows.Next() {
		if err := rows.Scan(&row); err != nil {
			return err
		}
		var unpackErr error
		payload, unpackErr = Unpack(payload[:0], row)
		if err := visit(payload, unpackErr); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Read appends the payload in the only row of a query to into, and fails with
// sql.ErrNoRows when there is none.
func Read(ctx context.Context, tx *sql.Tx, into []byte, query string, args ...any) (_ []byte, err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return into, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	if !rows.Next() {
		return into, errors.Join(rows.Err(), sql.ErrNoRows)
	}
	var row sql.RawBytes
	if err := rows.Scan(&row); err != nil {
		return into, err
	}
	return Unpack(into, row)
}
