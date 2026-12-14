//go:build windows

package settings

import "os"

// restrictFilePerm is a no-op on Windows: os.Chmod only toggles the read-only
// attribute there, and the per-user profile directory ACL already keeps the
// database private. Marking it read-only would break the next write.
func restrictFilePerm(string, os.FileMode) error {
	return nil
}
