//go:build windows

package fileio

import "os"

// RestrictPerm is a no-op on Windows: os.Chmod only toggles the read-only
// attribute there, and the per-user profile directory ACL already keeps the
// file private. Marking it read-only would break the next write.
func RestrictPerm(string, os.FileMode) error {
	return nil
}
