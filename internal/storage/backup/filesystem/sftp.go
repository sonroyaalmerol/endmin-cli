package filesystem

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
	// OnWindows is set for a Windows host, whose server names C:/x as /C:/x.
	OnWindows bool
}

// at is the name the server knows a path by.
func (s *SFTP) at(name string) string {
	if s.OnWindows && len(name) >= 2 && name[1] == ':' {
		return "/" + name
	}
	return name
}

func (s *SFTP) Windows() bool { return s.OnWindows }

var _ FS = (*SFTP)(nil)

func (s *SFTP) Lstat(name string) (fs.FileInfo, error)     { return s.Client.Lstat(s.at(name)) }
func (s *SFTP) ReadDir(name string) ([]fs.FileInfo, error) { return s.Client.ReadDir(s.at(name)) }
func (s *SFTP) Open(name string) (File, error)             { return s.Client.Open(s.at(name)) }
func (s *SFTP) Readlink(name string) (string, error)       { return s.Client.ReadLink(s.at(name)) }
func (s *SFTP) Create(name string) (io.WriteCloser, error) {
	return s.Client.OpenFile(s.at(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
}
func (s *SFTP) MkdirAll(name string) error { return s.Client.MkdirAll(s.at(name)) }

// Rename replaces what is at to, as a rename on this machine would.
func (s *SFTP) Rename(from, to string) error {
	if err := s.Client.PosixRename(s.at(from), s.at(to)); err == nil {
		return nil
	}
	return s.Client.Rename(s.at(from), s.at(to))
}
func (s *SFTP) Remove(name string) error                  { return s.Client.Remove(s.at(name)) }
func (s *SFTP) Symlink(target, name string) error         { return s.Client.Symlink(target, s.at(name)) }
func (s *SFTP) Chmod(name string, mode fs.FileMode) error { return s.Client.Chmod(s.at(name), mode) }
func (s *SFTP) Chtimes(name string, atime, mtime time.Time) error {
	return s.Client.Chtimes(s.at(name), atime, mtime)
}

// Lchown changes the owner of what a link points to as well: SFTP has no
// call that stays with the link.
func (s *SFTP) Lchown(name string, uid, gid int) error { return s.Client.Chown(s.at(name), uid, gid) }
func (s *SFTP) Host() string                           { return s.Name }

func (s *SFTP) Owner(info fs.FileInfo) Owner {
	stat, ok := info.Sys().(*sftp.FileStat)
	if !ok {
		return Owner{}
	}
	return Owner{UID: stat.UID, GID: stat.GID}
}
