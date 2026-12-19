package base

import (
	jsonv1 "encoding/json"
	jsonv2 "encoding/json/v2"
	"unsafe"
)

// Own is data as a string without copying it. The caller gives data up: it
// must not be written again, as the string would change with it. Use it to
// finish a string built in a byte slice, where string(data) would copy the
// whole of it once more.
func Own(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(data), len(data))
}

// v1 are encoding/json's own options, made once: json.Unmarshal makes them
// again on every call.
var v1 = jsonv1.DefaultOptionsV1()

// Unmarshal decodes data into v exactly as encoding/json.Unmarshal does,
// without remaking its options. For decoding on hot paths.
func Unmarshal(data []byte, v any) error {
	return jsonv2.Unmarshal(data, v, v1)
}

func Marshal(v any) ([]byte, error) {
	return jsonv2.Marshal(v, v1)
}

// View is data as a string without copying it, for a look at it that ends
// before data is written again.
func View(data []byte) string { return Own(data) }
