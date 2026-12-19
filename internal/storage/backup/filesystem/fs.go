// Package filesystem provides local and SFTP access for backup and restore.
package filesystem

import (
	"io"
	"io/fs"
	"time"
)

// FS is a file system the package works on: this machine or another one.
// Names use forward slashes.
type FS interface {
	Lstat(name string) (fs.FileInfo, error)
	ReadDir(name string) ([]fs.FileInfo, error)
	Open(name string) (File, error)
	Readlink(name string) (string, error)
	// Create makes or truncates a file.
	Create(name string) (io.WriteCloser, error)
	MkdirAll(name string) error
	Rename(from, to string) error
	Remove(name string) error
	Symlink(target, name string) error
	Chmod(name string, mode fs.FileMode) error
	Chtimes(name string, atime, mtime time.Time) error
	Lchown(name string, uid, gid int) error
	// Owner is what a file's information says beyond fs.FileInfo.
	Owner(info fs.FileInfo) Owner
	// Host names the machine, for snapshots.
	Host() string
	// Windows says whether the machine is Windows: names start with a drive
	// as C:/, and owners are no numbers.
	Windows() bool
}

// File is an open file that may be read at any place.
type File interface {
	io.ReadCloser
	io.ReaderAt
}

// Owner is who owns a file, and which file it is.
type Owner struct {
	UID, GID    uint32
	User, Group string
	Inode       uint64
	Device      uint64
	Links       uint64
	ChangeTime  time.Time
}
