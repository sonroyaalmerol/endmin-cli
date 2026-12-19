//go:build windows

// Package agy prepares shared directories for agy runtimes.
package agy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// fsctlSetReparsePoint attaches a reparse point to an existing directory handle.
	fsctlSetReparsePoint = 0x000900A4
	// ioReparseTagMountPoint marks a directory junction, which unlike a directory
	// symlink needs no administrator privilege and no Developer Mode.
	ioReparseTagMountPoint = 0xA0000003
)

// LinkDir creates the shared agy app data link. A real symlink is preferred,
// because it needs no NTFS-specific trick; when the process lacks the privilege
// (or symlink creation is disabled), fall back to an NTFS directory junction,
// which any user may create. Both failing surfaces an error naming the cause.
func LinkDir(target, link string) error {
	symlinkErr := os.Symlink(target, link)
	if symlinkErr == nil {
		return nil
	}
	// A missing target makes the link pointless under either mechanism, so keep
	// the original error rather than a confusing junction failure.
	if _, err := os.Stat(target); err != nil {
		return symlinkErr
	}
	if err := createJunction(target, link); err != nil {
		return errors.Join(
			fmt.Errorf("symlink: %w (symlinks need administrator privileges or Developer Mode)", symlinkErr),
			fmt.Errorf("junction: %w (junctions need a local NTFS volume)", err),
		)
	}
	return nil
}

// mountPointReparseBuffer mirrors the mount point flavour of REPARSE_DATA_BUFFER
// so the trailing path buffer can be filled in place.
type mountPointReparseBuffer struct {
	ReparseTag           uint32
	ReparseDataLength    uint16
	Reserved             uint16
	SubstituteNameOffset uint16
	SubstituteNameLength uint16
	PrintNameOffset      uint16
	PrintNameLength      uint16
	PathBuffer           [1]uint16
}

// createJunction makes link an NTFS directory junction pointing at target.
func createJunction(target, link string) error {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	// A junction stores both names in the NT object namespace.
	substitute := `\??\` + absTarget
	substituteUTF, err := syscall.UTF16FromString(substitute)
	if err != nil {
		return err
	}
	printUTF, err := syscall.UTF16FromString(substitute)
	if err != nil {
		return err
	}
	subChars := len(substituteUTF) - 1
	printChars := len(printUTF) - 1
	// 16 bytes of fixed header plus both NUL-terminated names.
	pathChars := subChars + 1 + printChars + 1
	buf := make([]byte, 16+pathChars*2)
	buffer := (*mountPointReparseBuffer)(unsafe.Pointer(&buf[0]))
	buffer.ReparseTag = ioReparseTagMountPoint
	buffer.ReparseDataLength = uint16(8 + pathChars*2)
	buffer.SubstituteNameOffset = 0
	buffer.SubstituteNameLength = uint16(subChars * 2)
	buffer.PrintNameOffset = uint16((subChars + 1) * 2)
	buffer.PrintNameLength = uint16(printChars * 2)
	names := unsafe.Slice(&buffer.PathBuffer[0], pathChars)
	written := copy(names, substituteUTF)
	copy(names[written:], printUTF)

	if err := os.Mkdir(link, 0o700); err != nil {
		return err
	}
	path, err := syscall.UTF16PtrFromString(link)
	if err != nil {
		return errors.Join(err, os.Remove(link))
	}
	// A reparse point is written through a handle opened on the directory itself,
	// which is why BACKUP_SEMANTICS and OPEN_REPARSE_POINT are both required.
	handle, err := windows.CreateFile(
		path,
		windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return errors.Join(err, os.Remove(link))
	}
	ioErr := windows.DeviceIoControl(
		handle,
		fsctlSetReparsePoint,
		&buf[0],
		uint32(len(buf)),
		nil,
		0,
		nil,
		nil,
	)
	closeErr := windows.CloseHandle(handle)
	if ioErr != nil {
		// The empty directory is now useless: removing it keeps the caller from
		// inspecting a half-created link that points at nothing.
		return errors.Join(ioErr, closeErr, os.Remove(link))
	}
	return closeErr
}
