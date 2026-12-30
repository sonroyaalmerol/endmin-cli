package fileio

import (
	"os"
	"sync/atomic"
)

var unsynced atomic.Bool

// SkipSync makes files count as written before the disk has them. Tests call
// it: what they write need not outlive a crash, and waiting for the disk took
// a good part of their time.
func SkipSync() { unsynced.Store(true) }

// Syncs reports whether writes wait for the disk.
func Syncs() bool { return !unsynced.Load() }

// Sync flushes f to the disk.
func Sync(f *os.File) error {
	if !Syncs() {
		return nil
	}
	return f.Sync()
}
