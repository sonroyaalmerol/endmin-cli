//go:build darwin

package agy

import (
	"errors"

	"golang.org/x/sys/unix"
)

func removeQuarantine(path string) error {
	err := unix.Removexattr(path, "com.apple.quarantine")
	if errors.Is(err, unix.ENOATTR) || errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}
