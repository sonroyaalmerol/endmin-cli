//go:build windows

// Package tree kills a process together with what it started.
package tree

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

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

// Alive reports whether pid still names a running process. Windows has no
// signal-0 probe, so the handle is opened with query and synchronize rights and
// its exit code is read: STILL_ACTIVE means the process is running. A
// WAIT_OBJECT_0 from a zero-timeout wait also means the process has exited, and
// ERROR_ACCESS_DENIED means the process exists but is owned by another user.
func Alive(pid int) bool {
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
