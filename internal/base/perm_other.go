//go:build !windows

package base

import "os"

// RestrictFilePerm narrows a file holding secrets to mode. Callers treat a
// failure as fatal: it would leave the file readable by other local users.
func RestrictFilePerm(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}
