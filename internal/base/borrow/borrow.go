// Package borrow reads byte slices as strings without copying them, and under
// the acpcheck tag catches a borrowed slice that is written while in use.
package borrow

import (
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

// View is data as a string without copying it, for a look at it that ends
// before data is written again.
func View(data []byte) string { return Own(data) }
