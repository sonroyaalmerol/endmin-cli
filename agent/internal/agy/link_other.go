//go:build !windows

// Package agy prepares shared directories for agy runtimes.
package agy

import "os"

// LinkDir creates the shared agy app data link. POSIX systems always have
// symlinks, so there is nothing to fall back to.
func LinkDir(target, link string) error {
	return os.Symlink(target, link)
}
