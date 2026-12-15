//go:build unix

package base

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// chmodFile applies perm to the temporary file before it becomes visible under
// the final name.
func chmodFile(f *os.File, perm os.FileMode) error {
	return f.Chmod(perm)
}

// ReplaceFile atomically installs tmp at path.
func ReplaceFile(tmp, path string) error {
	return os.Rename(tmp, path)
}

// syncDir flushes the directory entry so a crash cannot lose the rename. Not
// every filesystem supports fsync on directories, so the errors that merely mean
// "not supported here" are tolerated.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	if errors.Is(syncErr, syscall.EINVAL) || errors.Is(syncErr, syscall.ENOTSUP) || errors.Is(syncErr, syscall.EBADF) {
		syncErr = nil
	}
	return errors.Join(syncErr, d.Close())
}

var ErrLocked = errors.New("filelock: locked")

func LockFile(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, syscall.LOCK_EX); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return func() error {
		return errors.Join(flock(f, syscall.LOCK_UN), f.Close())
	}, nil
}

func TryLockFile(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(ErrLocked, f.Close())
		}
		return nil, errors.Join(err, f.Close())
	}
	return func() error {
		return errors.Join(flock(f, syscall.LOCK_UN), f.Close())
	}, nil
}

// IsLocked reports whether another handle currently holds the lock at path.
// The file is opened read-only and never created: a missing lock file means
// nothing holds it, so callers can probe state without leaving artifacts
// behind. The probe is a non-blocking shared lock (LOCK_SH|LOCK_NB), which lets
// concurrent probes run side by side instead of contending with one another
// while still failing against an exclusive (LOCK_EX) holder. The probe releases
// immediately, so a holder that appears between the probe and a later TryLock is
// still caught by TryLock itself.
func IsLocked(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := flock(f, syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, f.Close()
		}
		return false, errors.Join(err, f.Close())
	}
	return false, errors.Join(flock(f, syscall.LOCK_UN), f.Close())
}

func flock(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// openDBFile opens the database file read-write, creating it if needed. POSIX has
// no sharing modes, so a plain open already lets other processes read and
// replace the file concurrently.
func openDBFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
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

// Tree is a process tree that can be killed as a unit. A nil *Tree is a no-op.
type ProcTree struct {
	pid int
}

// Prepare makes cmd the leader of a new process group so every descendant
// inherits the group a later Kill targets.
func PrepareCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// Attach binds the already started process to a killable tree.
func AttachProcTree(proc *os.Process) (*ProcTree, error) {
	if proc == nil {
		return nil, os.ErrProcessDone
	}
	return &ProcTree{pid: proc.Pid}, nil
}

// Kill terminates every process in the tree's process group.
func (t *ProcTree) Kill() error {
	if t == nil || t.pid <= 0 {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-t.pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// Signal delivers a graceful signal to every process in the tree's group.
func (t *ProcTree) Signal(sig os.Signal) error {
	if t == nil || t.pid <= 0 {
		return os.ErrProcessDone
	}
	value, ok := sig.(syscall.Signal)
	if !ok {
		return errors.New("proctree: unsupported signal")
	}
	err := syscall.Kill(-t.pid, value)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// Close releases the tree's bookkeeping. Unix process groups need no handle,
// so the group simply stays addressable by pid until it dies.
func (t *ProcTree) Close() error {
	return nil
}

// KillGroup kills the process group of pid, which must have been prepared by
// Prepare.
func KillPIDGroup(pid int) error {
	return (&ProcTree{pid: pid}).Kill()
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	if errors.Is(err, syscall.EPERM) {
		return true
	}
	if errors.Is(err, syscall.ESRCH) {
		return false
	}
	return true
}

const ownerLocksSupported = true

func closeAndRemove(path string, lock *os.File) error {
	removeErr := removeAll(path)
	var closeErr error
	if lock != nil {
		closeErr = lock.Close()
	}
	return errors.Join(removeErr, closeErr)
}

func scratchLockFile(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK), errors.Is(err, syscall.EAGAIN):
			return false, nil
		default:
			return false, err
		}
	}
}
