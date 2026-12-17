package wire

import (
	"io"
	"math"
	"reflect"

	"github.com/fxamacker/cbor/v2"
)

// The protocol is CBOR: compact, quick to read and write, and each frame
// ends where its encoding does, so frames follow each other on the stream
// with nothing between them. Encoding is deterministic, so two values are
// the same exactly when their bytes are.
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

// Decoder reads frames one after another from a stream.
type Decoder struct{ dec *cbor.Decoder }

func NewDecoder(r io.Reader) *Decoder { return &Decoder{dec: decMode.NewDecoder(r)} }

func (d *Decoder) Decode(frame *Frame) error { return d.dec.Decode(frame) }
