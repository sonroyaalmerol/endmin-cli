package filesystem

import (
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// Local is this machine.
type Local struct {
	mu     sync.Mutex
	users  map[uint32]string
	groups map[uint32]string
}

var _ FS = (*Local)(nil)

func local(name string) string { return filepath.FromSlash(name) }

func (*Local) Lstat(name string) (fs.FileInfo, error) { return os.Lstat(local(name)) }

func (*Local) ReadDir(name string) ([]fs.FileInfo, error) {
	entries, err := os.ReadDir(local(name))
	if err != nil {
		return nil, err
	}
	infos := make([]fs.FileInfo, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			// The entry went away while the folder was read.
			continue
		}
		infos = append(infos, info)
	}
	return infos, nil
}

func (*Local) Open(name string) (File, error)       { return os.Open(local(name)) }
func (*Local) Readlink(name string) (string, error) { return os.Readlink(local(name)) }
func (*Local) Create(name string) (io.WriteCloser, error) {
	return os.OpenFile(local(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
}
func (*Local) MkdirAll(name string) error                { return os.MkdirAll(local(name), 0o700) }
func (*Local) Rename(from, to string) error              { return os.Rename(local(from), local(to)) }
func (*Local) Remove(name string) error                  { return os.Remove(local(name)) }
func (*Local) Symlink(target, name string) error         { return os.Symlink(target, local(name)) }
func (*Local) Chmod(name string, mode fs.FileMode) error { return os.Chmod(local(name), mode) }
func (*Local) Chtimes(name string, atime, mtime time.Time) error {
	return os.Chtimes(local(name), atime, mtime)
}
func (*Local) Lchown(name string, uid, gid int) error { return os.Lchown(local(name), uid, gid) }

func (*Local) Windows() bool { return runtime.GOOS == "windows" }

func (*Local) Host() string {
	host, err := os.Hostname()
	if err != nil {
		return "localhost"
	}
	return host
}

func (l *Local) Owner(info fs.FileInfo) Owner {
	owner := ownerOf(info)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.users == nil {
		l.users, l.groups = map[uint32]string{}, map[uint32]string{}
	}
	if name, ok := l.users[owner.UID]; ok {
		owner.User = name
	} else if found, err := user.LookupId(strconv.Itoa(int(owner.UID))); err == nil {
		owner.User, l.users[owner.UID] = found.Username, found.Username
	} else {
		l.users[owner.UID] = ""
	}
	if name, ok := l.groups[owner.GID]; ok {
		owner.Group = name
	} else if found, err := user.LookupGroupId(strconv.Itoa(int(owner.GID))); err == nil {
		owner.Group, l.groups[owner.GID] = found.Name, found.Name
	} else {
		l.groups[owner.GID] = ""
	}
	return owner
}
