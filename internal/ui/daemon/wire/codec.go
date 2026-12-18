package wire

import (
	"io"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
)

// The protocol is CBOR (see package cbor): compact, quick to read and
// write, and each frame ends where its encoding does, so frames follow each
// other on the stream with nothing between them.

// Raw is a value still encoded, to be decoded once its type is known.
type Raw = cbor.Raw

func Marshal(v any) ([]byte, error) { return cbor.Marshal(v) }

func Unmarshal(data []byte, v any) error { return cbor.Unmarshal(data, v) }

// Decoder reads frames one after another from a stream.
type Decoder struct{ dec *cbor.Decoder }

func NewDecoder(r io.Reader) *Decoder { return &Decoder{dec: cbor.NewDecoder(r)} }

func (d *Decoder) Decode(frame *Frame) error { return d.dec.Decode(frame) }
