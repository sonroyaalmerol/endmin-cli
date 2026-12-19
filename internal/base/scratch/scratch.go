// Package scratch gives a session private temporary directories, and sweeps
// the ones whose owner is gone.
package scratch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

const (
	ownerLockName = ".owner.lock"
	stagingPrefix = ".pending-"
	lockGrace     = time.Minute
)

var errOwnerLocked = errors.New("scratch: ownership lock is held")

type Dir struct {
	path string
	lock *os.File

	once sync.Once
	err  error
}

func New(parent string) (*Dir, error) {
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	if err := Sweep(parent); err != nil {
		return nil, err
	}
	pid := os.Getpid()
	prefix := fmt.Sprintf("%s%d-", stagingPrefix, pid)
	staging, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(parent, fmt.Sprintf("%d-%s", pid, strings.TrimPrefix(filepath.Base(staging), prefix)))
	if err := os.Rename(staging, path); err != nil {
		return nil, errors.Join(err, removeAll(staging))
	}
	lock, err := createOwnerLock(path)
	if err != nil {
		return nil, errors.Join(err, removeAll(path))
	}
	return &Dir{path: path, lock: lock}, nil
}

func createOwnerLock(path string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(path, ownerLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	acquired, lockErr := scratchLockFile(lock)
	if lockErr == nil && !acquired {
		lockErr = errOwnerLocked
	}
	if lockErr != nil {
		return nil, errors.Join(lockErr, lock.Close())
	}
	return lock, nil
}

func Sweep(parent string) error {
	entries, err := os.ReadDir(parent)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !ownerLocksSupported {
		return nil
	}
	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(parent, entry.Name())
		if strings.HasPrefix(entry.Name(), stagingPrefix) {
			if err := sweepStaging(entry, path); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		pid, ok := ownerPID(entry.Name())
		if !ok {
			continue
		}
		if err := sweepDir(entry, path, pid); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func sweepDir(entry fs.DirEntry, path string, pid int) error {
	return sweepEntry(path, func() error {
		return sweepLockless(entry, path, pid)
	})
}

func sweepStaging(entry fs.DirEntry, path string) error {
	info, err := entry.Info()
	if err != nil || time.Since(info.ModTime()) < lockGrace {
		return nil
	}
	return sweepEntry(path, func() error {
		return sweepStale(entry, path)
	})
}

func sweepEntry(path string, lockless func() error) error {
	lock, err := os.OpenFile(filepath.Join(path, ownerLockName), os.O_RDWR, 0)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return lockless()
	}
	acquired, lockErr := scratchLockFile(lock)
	if lockErr != nil || !acquired {
		return lock.Close()
	}
	return closeAndRemove(path, lock)
}

func sweepLockless(entry fs.DirEntry, path string, pid int) error {
	if pid == os.Getpid() || process.Alive(pid) {
		return nil
	}
	return sweepStale(entry, path)
}

func sweepStale(entry fs.DirEntry, path string) error {
	info, err := entry.Info()
	if err != nil || time.Since(info.ModTime()) < lockGrace {
		return nil
	}
	return os.RemoveAll(path)
}

func ownerPID(name string) (int, bool) {
	prefix, _, ok := strings.Cut(name, "-")
	if !ok || prefix == "" {
		return 0, false
	}
	for _, r := range prefix {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	pid, err := strconv.Atoi(prefix)
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func (d *Dir) Path() string {
	return d.path
}

func (d *Dir) Map(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	absolute := path
	if !filepath.IsAbs(absolute) {
		var err error
		absolute, err = filepath.Abs(absolute)
		if err != nil {
			return "", false
		}
	}
	absolute = filepath.Clean(absolute)
	if relative, ok := relativeTo(d.path, absolute); ok {
		return filepath.Join(d.path, relative), true
	}
	for _, root := range tmpRoots() {
		relative, ok := relativeTo(root, absolute)
		if !ok {
			continue
		}
		return filepath.Join(d.path, relative), true
	}
	return "", false
}

func (d *Dir) Close() error {
	d.once.Do(func() {
		d.err = closeAndRemove(d.path, d.lock)
	})
	return d.err
}

func relativeTo(root, path string) (string, bool) {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	if filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false
	}
	return relative, true
}

func tmpRoots() []string {
	tempDir := filepath.Clean(os.TempDir())
	roots := []string{tempDir, scratchResolve(tempDir)}
	seen := make(map[string]bool, len(roots)*2)
	out := make([]string, 0, len(roots)*2)
	for _, root := range roots {
		for _, candidate := range []string{root, scratchResolve(root)} {
			if candidate == "" || seen[candidate] {
				continue
			}
			seen[candidate] = true
			out = append(out, candidate)
		}
	}
	return out
}

func scratchResolve(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return resolved
}

func removeAll(path string) error {
	first := os.RemoveAll(path)
	if first == nil {
		return nil
	}
	chmodErr := chmodDirs(path)
	retry := os.RemoveAll(path)
	if retry == nil {
		return nil
	}
	return errors.Join(first, chmodErr, retry)
}

func chmodDirs(root string) error {
	var errs []error
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if chmodErr := os.Chmod(path, 0o700); chmodErr != nil {
				errs = append(errs, err)
			}
			return nil
		}
		if entry.IsDir() {
			if chmodErr := os.Chmod(path, 0o700); chmodErr != nil {
				errs = append(errs, chmodErr)
			}
		}
		return nil
	})
	return errors.Join(append([]error{walkErr}, errs...)...)
}
