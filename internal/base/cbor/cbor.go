// Package cbor is the one CBOR encoding of endmin: what the daemon says to
// its frontends and what it keeps of runs on disk. Encoding is deterministic,
// so two values are the same exactly when their bytes are, and times keep
// their microseconds.
package cbor

import (
	"bytes"
	"io"
	"math"
	"reflect"

	fxcbor "github.com/fxamacker/cbor/v2"
)

var (
	encMode fxcbor.UserBufferEncMode
	decMode fxcbor.DecMode
)

func init() {
	opts := fxcbor.CoreDetEncOptions()
	opts.Time = fxcbor.TimeUnixMicro
	opts.TimeTag = fxcbor.EncTagNone
	var err error
	if encMode, err = opts.UserBufferEncMode(); err != nil {
		panic(err)
	}
	decMode, err = fxcbor.DecOptions{
		DefaultMapType:   reflect.TypeOf(map[string]any(nil)),
		MaxArrayElements: math.MaxInt32,
		MaxMapPairs:      math.MaxInt32,
		MaxNestedLevels:  256,
		// Tool output can hold any bytes, such as a binary a command printed;
		// one such string must not make a whole run or frame unreadable.
		UTF8: fxcbor.UTF8DecodeInvalid,
	}.DecMode()
	if err != nil {
		panic(err)
	}
}

// Raw is a value still encoded, to be decoded once its type is known.
type Raw = fxcbor.RawMessage

type Tag = fxcbor.Tag

func Marshal(v any) ([]byte, error) { return encMode.Marshal(v) }

// MarshalToBuffer appends v directly. On error, discard any partial output.
func MarshalToBuffer(v any, buf *bytes.Buffer) error { return encMode.MarshalToBuffer(v, buf) }

func Unmarshal(data []byte, v any) error { return decMode.Unmarshal(data, v) }

type Encoder struct{ enc *fxcbor.Encoder }

func NewEncoder(w io.Writer) *Encoder { return &Encoder{enc: encMode.NewEncoder(w)} }

func (e *Encoder) Encode(v any) error { return e.enc.Encode(v) }

// Decoder reads values one after another from a stream.
type Decoder struct{ dec *fxcbor.Decoder }

func NewDecoder(r io.Reader) *Decoder { return &Decoder{dec: decMode.NewDecoder(r)} }

func (d *Decoder) Decode(v any) error { return d.dec.Decode(v) }

func (d *Decoder) NumBytesRead() int { return d.dec.NumBytesRead() }
