package sandbox

import (
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// Resolve Seatbelt at runtime so an OS without this API can still run
// endmin with sandboxing off. This uses the Darwin syscall ABI used by x/sys.
//
//go:cgo_import_dynamic endmin_dlsym dlsym "/usr/lib/libSystem.B.dylib"
//go:linkname callDarwin syscall.syscall
//go:uintptrescapes
func callDarwin(fn, a, b, c uintptr) (uintptr, uintptr, syscall.Errno)

var lookupSymbol uintptr

func runRestricted(path string, argv []string, root string, write bool) (int, error) {
	if strings.IndexFunc(root, func(r rune) bool { return r < 32 }) >= 0 {
		return 0, errors.New("unsupported control character in workspace")
	}
	profile := "(version 1)(allow default)(deny file-write*)(deny network*) (allow file-write* (literal " + strconv.Quote(os.DevNull) + ")) "
	if write {
		profile += "(allow file-write* (subpath " + strconv.Quote(root) + "))"
	}
	symbol := append([]byte("sandbox_init"), 0)
	initFn, _, lookupErr := callDarwin(lookupSymbol, ^uintptr(1), uintptr(unsafe.Pointer(&symbol[0])), 0)
	runtime.KeepAlive(symbol)
	if initFn == 0 || lookupErr != 0 {
		return 0, errors.New("macOS Seatbelt unavailable")
	}
	rule := append([]byte(profile), 0)
	var msg *byte
	rc, _, initErr := callDarwin(initFn, uintptr(unsafe.Pointer(&rule[0])), 0, uintptr(unsafe.Pointer(&msg)))
	runtime.KeepAlive(rule)
	if int32(rc) != 0 || initErr != 0 {
		return 0, errors.New("macOS rejected sandbox policy")
	}
	return 0, syscall.Exec(path, argv, os.Environ())
}
