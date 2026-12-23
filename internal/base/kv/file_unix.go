//go:build unix

package kv

import "os"

// openDBFile opens the database file read-write, creating it if needed. POSIX has
// no sharing modes, so a plain open already lets other processes read and
// replace the file concurrently.
func openDBFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
}

func openDBFileReadOnly(path string) (*os.File, error) {
	return os.Open(path)
}

// installFile replaces the database file with the freshly built tmp file. A
// rename is atomic on POSIX and open handles keep pointing at the old inode, so
// readers never observe a partial file.
func (db *DB) installFile(tmp string) error {
	return os.Rename(tmp, db.path)
}

// sweepStale is a no-op: POSIX installs never rotate the database aside, so there
// are no stale ".old" files to remove.
func (db *DB) sweepStale() error {
	return nil
}
