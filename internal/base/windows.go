//go:build windows

package base

import (
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	// replaceRetryDelay is the pause between attempts when a virus scanner or
	// indexer holds a transient handle on the destination.
	replaceRetryDelay = 10 * time.Millisecond
	// replaceAttempts bounds the retry loop so a permanently locked file still
	// fails in bounded time.
	replaceAttempts = 20
)

// chmodFile is a no-op on Windows: the filesystem has no POSIX permission bits
// and os.File.Chmod only toggles the read-only attribute.
func chmodFile(*os.File, os.FileMode) error {
	return nil
}

// SyncDir is a no-op on Windows: directories cannot be fsynced and NTFS
// metadata updates are journaled by the operating system.
func SyncDir(string) error {
	return nil
}

// ReplaceFile installs tmp at path, replacing an existing file. MoveFileEx with
// MOVEFILE_REPLACE_EXISTING is the Windows equivalent of rename(2); the write
// through flag flushes the change to disk before returning. Transient sharing
// violations (antivirus, search indexer) are retried with a short backoff.
func ReplaceFile(tmp, path string) error {
	src, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	err = moveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	for attempt := 0; attempt < replaceAttempts && isTransientRenameError(err); attempt++ {
		windows.SleepEx(uint32(replaceRetryDelay/time.Millisecond), false)
		err = moveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	}
	return err
}

func moveFileEx(src, dst *uint16, flags uint32) error {
	return windows.MoveFileEx(src, dst, flags)
}

// isTransientRenameError reports whether the failure is one that commonly clears
// on its own when another process closes its handle.
func isTransientRenameError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

var ErrLocked = errors.New("filelock: locked")

func LockFile(path string) (func() error, error) {
	return lockFile(path, windows.LOCKFILE_EXCLUSIVE_LOCK)
}

func TryLockFile(path string) (func() error, error) {
	return lockFile(path, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY)
}

func lockFile(path string, flags uint32) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockRange(f, flags); err != nil {
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, errors.Join(ErrLocked, f.Close())
		}
		return nil, errors.Join(err, f.Close())
	}
	return func() error {
		return errors.Join(unlockRange(f), f.Close())
	}, nil
}

// IsLocked reports whether another handle currently holds the lock at path.
// The file is opened read-only and never created, so a probe leaves no
// artifacts behind. LockFileEx byte-range locks belong to the handle rather
// than the process, so a shared probe on a fresh handle still contends with the
// exclusive lock a holder keeps on its own handle. The probe releases
// immediately, so a holder that appears between the probe and a later TryLock
// is still caught by TryLock itself.
func IsLocked(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	// A shared lock is enough to detect an exclusive holder and needs no write
	// access, so it works with a read-only probe handle.
	if err := lockRange(f, windows.LOCKFILE_FAIL_IMMEDIATELY); err != nil {
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return true, f.Close()
		}
		return false, errors.Join(err, f.Close())
	}
	return false, errors.Join(unlockRange(f), f.Close())
}

func lockRange(f *os.File, flags uint32) error {
	overlapped := new(windows.Overlapped)
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, overlapped)
}

func unlockRange(f *os.File) error {
	overlapped := new(windows.Overlapped)
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, overlapped)
}

// openDBFile opens the database file permitting other processes to read it and
// to delete or replace it while this handle stays open. Without
// FILE_SHARE_DELETE every concurrent reader would pin the file and compaction
// could never rotate it.
func openDBFile(path string) (*os.File, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

// installFile replaces the database file with the freshly built tmp file.
// Windows cannot rename over a file that is open, so the live handle is closed
// first, the current database is rotated to a unique ".old" name, and the tmp
// file takes the real name. The rotated file is removed best-effort; a crash in
// between leaves it for sweepStale. Concurrent readers opened the old file with
// FILE_SHARE_DELETE, so they keep working and db.fresh detects the replacement
// with os.SameFile.
func (db *DB) installFile(tmp string) error {
	if db.file != nil {
		if err := db.file.Close(); err != nil {
			return err
		}
		db.file = nil
	}
	old := db.path + "." + strconv.Itoa(os.Getpid()) + "." + strconv.FormatInt(time.Now().UnixNano(), 36) + ".old"
	if _, err := os.Lstat(db.path); err == nil {
		if err := ReplaceFile(db.path, old); err != nil {
			return err
		}
		defer func() {
			if rmErr := removeFile(old); rmErr != nil {
				return
			}
		}()
	}
	return ReplaceFile(tmp, db.path)
}

// sweepStale removes ".old" files left behind by a crash between rotation and
// cleanup. Callers hold the cross-process lock, so no live rotation is racing.
func (db *DB) sweepStale() error {
	matches, globErr := filepath.Glob(db.path + ".*.old")
	if globErr != nil {
		return nil
	}
	var errs error
	for _, match := range matches {
		errs = errors.Join(errs, removeFile(match))
	}
	return errs
}

// Tree is a process tree that can be killed as a unit. A nil *Tree is a no-op.
type ProcTree struct {
	pid int

	mu     sync.Mutex
	job    windows.Handle
	closed bool
}

// Prepare puts cmd into its own process group so a console control event can
// target the tree instead of the whole console.
func PrepareCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP
}

// Attach binds the already started process to a killable job object. When the
// job cannot be created or the process cannot be assigned, the returned Tree
// still works: Kill falls back to terminating the root process.
func AttachProcTree(proc *os.Process) (*ProcTree, error) {
	if proc == nil {
		return nil, os.ErrProcessDone
	}
	tree := &ProcTree{pid: proc.Pid}
	job, err := createJob()
	if err != nil {
		return tree, nil
	}
	if err := assignJob(job, uint32(proc.Pid)); err != nil {
		if closeErr := windows.CloseHandle(job); closeErr != nil {
			return tree, nil
		}
		return tree, nil
	}
	tree.job = job
	return tree, nil
}

func createJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
	); err != nil {
		return 0, errors.Join(err, windows.CloseHandle(job))
	}
	return job, nil
}

// assignJob opens a short-lived handle to the started process: the handle that
// created the process is not exported, and AssignProcessToJobObject only needs
// the quota and terminate rights to place the process in the job.
func assignJob(job windows.Handle, pid uint32) (err error) {
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, windows.CloseHandle(handle))
	}()
	return windows.AssignProcessToJobObject(job, handle)
}

// Kill terminates every process in the tree. It terminates the job when one is
// available and falls back to killing the root process otherwise.
func (t *ProcTree) Kill() error {
	if t == nil {
		return os.ErrProcessDone
	}
	t.mu.Lock()
	job, closed := t.job, t.closed
	t.mu.Unlock()
	if closed {
		return os.ErrProcessDone
	}
	if job != 0 {
		if err := windows.TerminateJobObject(job, 1); err == nil {
			return nil
		}
	}
	return killProcess(t.pid)
}

// Signal reports that this platform cannot deliver a graceful signal to an
// arbitrary child process; callers fall back to Kill.
func (t *ProcTree) Signal(os.Signal) error {
	return errors.ErrUnsupported
}

// Close releases the job handle. Because the job sets KILL_ON_JOB_CLOSE,
// closing it after cmd.Wait also tears down any leftover descendant.
func (t *ProcTree) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	t.closed = true
	if t.job == 0 {
		return nil
	}
	err := windows.CloseHandle(t.job)
	t.job = 0
	return err
}

// KillGroup kills the process group of pid, which must have been prepared by
// Prepare.
func KillPIDGroup(pid int) error {
	return killProcess(pid)
}

func killProcess(pid int) error {
	if pid <= 0 {
		return os.ErrProcessDone
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("proctree: find %d: %w", pid, err)
	}
	err = proc.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return os.ErrProcessDone
	}
	return err
}

const stillActive = 259

// processAlive reports whether pid still names a running process. Windows has no
// signal-0 probe, so the handle is opened with query and synchronize rights and
// its exit code is read: STILL_ACTIVE means the process is running. A
// WAIT_OBJECT_0 from a zero-timeout wait also means the process has exited, and
// ERROR_ACCESS_DENIED means the process exists but is owned by another user.
func processAlive(pid int) bool {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		switch {
		case errors.Is(err, windows.ERROR_ACCESS_DENIED):
			return true
		case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
			return false
		default:
			return true
		}
	}
	defer func() {
		if closeErr := windows.CloseHandle(handle); closeErr != nil {
			return
		}
	}()
	if event, waitErr := windows.WaitForSingleObject(handle, 0); waitErr == nil && event == windows.WAIT_OBJECT_0 {
		return false
	}
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return true
	}
	return code == stillActive
}

const ownerLocksSupported = true

func closeAndRemove(path string, lock *os.File) error {
	var closeErr error
	if lock != nil {
		closeErr = lock.Close()
	}
	return errors.Join(closeErr, removeAll(path))
}

// lockFile takes a non-blocking exclusive byte-range lock on the first byte of
// the owner lock file. Byte-range locks belong to the handle, so a second
// process gets ERROR_LOCK_VIOLATION instead of a shared lock and Sweep can tell
// a live owner from a stale directory.
func scratchLockFile(f *os.File) (bool, error) {
	overlapped := new(windows.Overlapped)
	err := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, overlapped,
	)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, windows.ERROR_LOCK_VIOLATION):
		return false, nil
	default:
		return false, err
	}
}
