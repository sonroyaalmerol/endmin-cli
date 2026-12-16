package backup

import (
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/pkg/sftp"
)

// SFTP is another machine, reached over the SFTP subsystem of ssh.
type SFTP struct {
	Client *sftp.Client
	Name   string
}

var _ FS = (*SFTP)(nil)

func (s *SFTP) Lstat(name string) (fs.FileInfo, error)     { return s.Client.Lstat(name) }
func (s *SFTP) ReadDir(name string) ([]fs.FileInfo, error) { return s.Client.ReadDir(name) }
func (s *SFTP) Open(name string) (File, error)             { return s.Client.Open(name) }
func (s *SFTP) Readlink(name string) (string, error)       { return s.Client.ReadLink(name) }
func (s *SFTP) Create(name string) (io.WriteCloser, error) {
	return s.Client.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
}
func (s *SFTP) MkdirAll(name string) error { return s.Client.MkdirAll(name) }

// Rename replaces what is at to, as a rename on this machine would.
func (s *SFTP) Rename(from, to string) error {
	if err := s.Client.PosixRename(from, to); err == nil {
		return nil
	}
	return s.Client.Rename(from, to)
}
func (s *SFTP) Remove(name string) error                  { return s.Client.Remove(name) }
func (s *SFTP) Symlink(target, name string) error         { return s.Client.Symlink(target, name) }
func (s *SFTP) Chmod(name string, mode fs.FileMode) error { return s.Client.Chmod(name, mode) }
func (s *SFTP) Chtimes(name string, atime, mtime time.Time) error {
	return s.Client.Chtimes(name, atime, mtime)
}

// Lchown changes the owner of what a link points to as well: SFTP has no
// call that stays with the link.
func (s *SFTP) Lchown(name string, uid, gid int) error { return s.Client.Chown(name, uid, gid) }
func (s *SFTP) Host() string                           { return s.Name }

func (s *SFTP) Owner(info fs.FileInfo) Owner {
	stat, ok := info.Sys().(*sftp.FileStat)
	if !ok {
		return Owner{}
	}
	return Owner{UID: stat.UID, GID: stat.GID}
}
