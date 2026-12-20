package wire

import (
	"bytes"
	"io"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
)

// The protocol is CBOR (see package cbor): compact, quick to read and
// write, and each frame ends where its encoding does, so frames follow each
// other on the stream with nothing between them.

// Raw is a value still encoded, to be decoded once its type is known.
type Raw = cbor.Raw

func Marshal(v any) ([]byte, error) { return cbor.Marshal(v) }

func Unmarshal(data []byte, v any) error { return cbor.Unmarshal(data, v) }

// EncodeFrame gives the outgoing queue its own copy so the sender can
// immediately reuse its input. Return the buffer to base.Buffers after writing.
func EncodeFrame(v ValueFrame) (*bytes.Buffer, error) {
	buf := base.Buffers.Get()
	if err := cbor.MarshalToBuffer(v, buf); err != nil {
		base.Buffers.Put(buf)
		return nil, err
	}
	return buf, nil
}

// Decoder reads frames one after another from a stream.
type Decoder struct{ dec *cbor.Decoder }

func NewDecoder(r io.Reader) *Decoder { return &Decoder{dec: cbor.NewDecoder(r)} }

func (d *Decoder) Decode(frame *Frame) error { return d.dec.Decode(frame) }
