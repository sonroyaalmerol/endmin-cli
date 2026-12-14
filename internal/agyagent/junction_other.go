//go:build !windows

package agyagent

import "os"

// linkDir creates the shared agy app data link. POSIX systems always have
// symlinks, so there is nothing to fall back to.
func linkDir(target, link string) error {
	return os.Symlink(target, link)
}
