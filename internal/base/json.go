package base

import (
	jsonv1 "encoding/json"
	jsonv2 "encoding/json/v2"
)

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
