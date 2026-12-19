package sandbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Each command receives a new AppContainer identity with no network
// capabilities. Never reuse a SID that might retain access from a prior run.
func runRestricted(path string, argv []string, root string, write bool) (code int, err error) {
	id := rand.Text()
	name, err := windows.UTF16PtrFromString("endmin." + id)
	if err != nil {
		return 0, err
	}
	userenv := windows.NewLazySystemDLL("userenv.dll")
	create := userenv.NewProc("CreateAppContainerProfile")
	remove := userenv.NewProc("DeleteAppContainerProfile")
	if err := create.Find(); err != nil {
		return 0, err
	}
	if err := remove.Find(); err != nil {
		return 0, err
	}
	var sid *windows.SID

	hr, _, lastErr := create.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if int32(hr) < 0 {
		return 0, fmt.Errorf("create AppContainer: HRESULT %#x (last error %v)", uint32(hr), lastErr)
	}
	defer func() {
		err = errors.Join(err, windows.FreeSid(sid))
		hr, _, lastErr := remove.Call(uintptr(unsafe.Pointer(name)))
		if int32(hr) < 0 {
			err = errors.Join(err, fmt.Errorf("delete AppContainer: HRESULT %#x (last error %v)", uint32(hr), lastErr))
		}
	}()
	rights := windows.ACCESS_MASK(windows.FILE_GENERIC_EXECUTE | windows.FILE_GENERIC_READ)
	if write {
		const deleteChild = 0x0040
		rights |= windows.FILE_GENERIC_WRITE | deleteChild
	}
	if err := workspaceAccess(root, sid, windows.GRANT_ACCESS, rights); err != nil {
		return 0, fmt.Errorf("grant workspace: %w", err)
	}
	defer func() { err = errors.Join(err, workspaceAccess(root, sid, windows.REVOKE_ACCESS, 0)) }()
	return appContainerProcess(path, argv, sid)
}

// Merge with the current ACL on both grant and revoke. Restoring a stale
// descriptor would overwrite unrelated permission changes.
func workspaceAccess(root string, sid *windows.SID, mode windows.ACCESS_MODE, rights windows.ACCESS_MASK) error {
	sd, err := windows.GetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if acl == nil {
		return errors.New("workspace lacks a discretionary access list")
	}
	entry := windows.EXPLICIT_ACCESS{AccessPermissions: rights, AccessMode: mode, Inheritance: windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)}}
	updated, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{entry}, acl)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, updated, nil)
}

func appContainerProcess(path string, argv []string, sid *windows.SID) (code int, err error) {
	exe, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return 0, err
	}
	defer attrs.Delete()
	const securityCapabilities = 0x00020009
	caps := struct {
		sid             *windows.SID
		capabilities    *windows.SIDAndAttributes
		count, reserved uint32
	}{sid: sid}
	if err := attrs.Update(securityCapabilities, unsafe.Pointer(&caps), unsafe.Sizeof(caps)); err != nil {
		return 0, err
	}
	handles := [3]windows.Handle{windows.Handle(os.Stdin.Fd()), windows.Handle(os.Stdout.Fd()), windows.Handle(os.Stderr.Fd())}
	for _, h := range handles {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return 0, err
		}
	}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return 0, err
	}
	var startup windows.StartupInfoEx
	startup.Cb = uint32(unsafe.Sizeof(startup))
	startup.Flags = windows.STARTF_USESTDHANDLES
	startup.StdInput, startup.StdOutput, startup.StdErr = handles[0], handles[1], handles[2]
	startup.ProcThreadAttributeList = attrs.List()
	// AppContainer launches can reset an inherited directory to the drive root.
	cwd, err := os.Getwd()
	if err != nil {
		return 0, err
	}
	directory, err := windows.UTF16PtrFromString(cwd)
	if err != nil {
		return 0, err
	}
	// Windows PowerShell can initialize its own provider location at the
	// drive root in an AppContainer. Hand off the path as data, never as code.
	switch strings.ToLower(filepath.Base(path)) {
	case "powershell.exe", "pwsh.exe":
		if err := os.Setenv("ENDMIN_SANDBOX_CWD", cwd); err != nil {
			return 0, err
		}
		// The host may be a Git Bash or CI profile whose module path points at
		// directories the AppContainer cannot read; module auto-discovery then
		// fails or stalls for tens of seconds.
		if modules := powershellModulePath(path, os.Getenv("SystemRoot")); modules != "" {
			if err := os.Setenv("PSModulePath", modules); err != nil {
				return 0, err
			}
		}
		for i, arg := range argv {
			if (strings.EqualFold(arg, "-Command") || strings.EqualFold(arg, "-c")) && i+1 < len(argv) {
				// PowerShell can enumerate ancestors while resolving an absolute
				// path. A drive rooted at the workspace avoids granting access to
				// the user's profile or other parent directories. Importing the
				// built-in modules directly skips command auto-discovery.
				const setup = `try {
 [System.IO.Directory]::SetCurrentDirectory($env:ENDMIN_SANDBOX_CWD)
 Import-Module Microsoft.PowerShell.Management, Microsoft.PowerShell.Utility -ErrorAction Stop
 $null = New-PSDrive -Name Endmin -PSProvider FileSystem -Root $env:ENDMIN_SANDBOX_CWD -Scope Global -ErrorAction Stop
 Set-Location -LiteralPath 'Endmin:\' -ErrorAction Stop
 } catch { [Console]::Error.WriteLine("Cannot enter sandbox workspace $env:ENDMIN_SANDBOX_CWD ($($_.InvocationInfo.Line)): $_"); exit 125 }; `
				if argv[i+1] == "-" {
					argv[i+1] = setup + "& ([scriptblock]::Create([Console]::In.ReadToEnd()))"
				} else {
					argv[i+1] = setup + argv[i+1]
				}
				break
			}
		}
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return 0, err
	}
	var proc windows.ProcessInformation
	err = windows.CreateProcess(exe, line, nil, nil, true, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_NO_WINDOW, nil, directory, &startup.StartupInfo, &proc)
	runtime.KeepAlive(caps)
	runtime.KeepAlive(handles)
	if err != nil {
		return 0, fmt.Errorf("launch in AppContainer: %w", err)
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(proc.Thread), windows.CloseHandle(proc.Process)) }()
	if _, err := windows.WaitForSingleObject(proc.Process, windows.INFINITE); err != nil {
		return 0, err
	}
	var result uint32
	if err := windows.GetExitCodeProcess(proc.Process, &result); err != nil {
		return 0, err
	}
	return int(result), nil
}

// Only the modules shipped beside the PowerShell that was launched are
// readable inside the AppContainer, so auto-discovery must not search the
// host's own module directories.
func powershellModulePath(exe, systemRoot string) string {
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		resolved = exe
	}
	sibling := filepath.Join(filepath.Dir(resolved), "Modules")
	if info, err := os.Stat(sibling); err == nil && info.IsDir() {
		return sibling
	}
	if !strings.EqualFold(filepath.Base(exe), "powershell.exe") || systemRoot == "" {
		return ""
	}
	legacy := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "Modules")
	if info, err := os.Stat(legacy); err == nil && info.IsDir() {
		return legacy
	}
	return ""
}
