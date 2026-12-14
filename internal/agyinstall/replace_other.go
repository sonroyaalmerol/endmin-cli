//go:build !windows

package agyinstall

import "os"

// replaceBinary installs tmp at dest, replacing an existing binary. Off Windows
// rename(2) already replaces the destination atomically.
func replaceBinary(tmp, dest string) error {
	return os.Rename(tmp, dest)
}
