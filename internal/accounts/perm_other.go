//go:build !unix && !windows

package accounts

import "os"

// restrictFilePerm applies the POSIX mode on the remaining platforms, which
// generally model permissions the same way.
func restrictFilePerm(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}
