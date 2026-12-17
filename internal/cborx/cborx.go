// Package cborx is the one CBOR encoding of endmin: what the daemon says to
// its frontends and what it keeps of runs on disk. Encoding is deterministic,
// so two values are the same exactly when their bytes are, and times keep
// their microseconds.
package cborx

import (
	"io"
	"math"
	"reflect"

	"github.com/fxamacker/cbor/v2"
)

var (
	encMode cbor.EncMode
	decMode cbor.DecMode
)

func init() {
	opts := cbor.CoreDetEncOptions()
	opts.Time = cbor.TimeUnixMicro
	opts.TimeTag = cbor.EncTagNone
	var err error
	if encMode, err = opts.EncMode(); err != nil {
		panic(err)
	}
	decMode, err = cbor.DecOptions{
		DefaultMapType:   reflect.TypeOf(map[string]any(nil)),
		MaxArrayElements: math.MaxInt32,
		MaxMapPairs:      math.MaxInt32,
		MaxNestedLevels:  256,
	}.DecMode()
	if err != nil {
		panic(err)
	}
}

// Raw is a value still encoded, to be decoded once its type is known.
type Raw = cbor.RawMessage

func Marshal(v any) ([]byte, error) { return encMode.Marshal(v) }

func Unmarshal(data []byte, v any) error { return decMode.Unmarshal(data, v) }

// Decoder reads values one after another from a stream.
type Decoder struct{ dec *cbor.Decoder }

func NewDecoder(r io.Reader) *Decoder { return &Decoder{dec: decMode.NewDecoder(r)} }

func (d *Decoder) Decode(v any) error { return d.dec.Decode(v) }

// Diagnose shows an encoded value as text, for logs and fallbacks.
func Diagnose(data []byte) (string, error) { return cbor.Diagnose(data) }
