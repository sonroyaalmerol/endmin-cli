//go:build !unix && !windows

package settings

import "os"

// restrictFilePerm applies the POSIX mode on the remaining platforms.
func restrictFilePerm(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}
