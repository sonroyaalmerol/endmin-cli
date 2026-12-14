//go:build unix

package settings

import "os"

// restrictFilePerm narrows the settings database to its owner on POSIX systems.
// The store holds provider secrets, so a failure to restrict it is fatal.
func restrictFilePerm(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}
