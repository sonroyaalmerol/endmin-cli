//go:build windows

// Package process manages child processes and shutdown signals.
package process

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Detach lets cmd outlive this process and its console.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
		HideWindow:    true,
	}
}

// ShutdownSignals are the signals that stop the JSON-RPC server. Windows only
// delivers os.Interrupt (Ctrl-C / Ctrl-Break); there is no SIGTERM or SIGHUP.
func ShutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// TerminalSignals are the signals that stop the terminal UI. Ctrl-C stays with the
// UI as an in-app cancel, so shutdown relies on its own key bindings.
func TerminalSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
