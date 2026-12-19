//go:build unix

// Package process manages child processes and shutdown signals.
package process

import (
	"os"
	"os/exec"
	"syscall"
)

// Detach lets cmd outlive this process and its terminal.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// ShutdownSignals are the signals that stop the JSON-RPC server.
func ShutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

// TerminalSignals are the signals that stop the terminal UI. SIGINT belongs to the
// UI itself (Ctrl-C is an in-app cancel), so the UI stops on SIGTERM/SIGHUP.
func TerminalSignals() []os.Signal {
	return []os.Signal{syscall.SIGTERM, syscall.SIGHUP}
}
