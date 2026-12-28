package wire

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
)

// appendWriter appends what is written to buf.
type appendWriter struct{ buf []byte }

func (w *appendWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	return len(p), nil
}

func Encode(v any, size int) ([]byte, error) {
	// The encoder writes through its own pooled buffer into this one, sized
	// once: given a bytes.Buffer it would grow it for the worst-case escaping
	// of every long string. The v1 options keep the output byte for byte what
	// json.Marshal makes.
	out := &appendWriter{buf: make([]byte, 0, size)}
	options := json.DefaultOptionsV1()
	if err := jsonv2.MarshalEncode(jsontext.NewEncoder(out, options), v, options); err != nil {
		return nil, err
	}
	return bytes.TrimRight(out.buf, "\n"), nil
}
