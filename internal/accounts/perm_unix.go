//go:build unix

package accounts

import "os"

// restrictFilePerm narrows the database file to its owner on POSIX systems. The
// caller already asked for a private path, so a permission failure is fatal: it
// would leave the credential database readable by every local user.
func restrictFilePerm(path string, mode os.FileMode) error {
	return os.Chmod(path, mode)
}
