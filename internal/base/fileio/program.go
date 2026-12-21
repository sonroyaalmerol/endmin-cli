package fileio

import (
	"errors"
	"io"
	"os"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
)

// programMagic is how compiled programs and libraries start: ELF, Mach-O in
// both widths and byte orders, and PE.
var programMagic = []string{"\x7fELF", "\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe", "\xfe\xed\xfa\xcf", "\xfe\xed\xfa\xce", "MZ"}

// IsProgram says whether the file at path is a compiled program or library.
func IsProgram(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	var head [4]byte
	n, err := io.ReadFull(file, head[:])
	if closeErr := file.Close(); closeErr != nil || err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false
	}
	start := borrow.View(head[:n])
	return slices.ContainsFunc(programMagic, func(magic string) bool { return len(start) >= len(magic) && start[:len(magic)] == magic })
}
