//go:build windows

package accounts

import "os"

// restrictFilePerm is a no-op on Windows. There is no POSIX mode bit to tighten:
// os.Chmod only toggles the read-only attribute, and an inherited ACL from the
// per-user profile directory already keeps the file private. Changing the
// read-only bit would instead make the database unwritable on the next open.
func restrictFilePerm(string, os.FileMode) error {
	return nil
}
