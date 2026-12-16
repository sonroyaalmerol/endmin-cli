package base

import "unsafe"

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
