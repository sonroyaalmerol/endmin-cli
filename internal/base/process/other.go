//go:build !unix && !windows

// Package process manages child processes and shutdown signals.
package process

import (
	"os"
	"os/exec"
)

func Detach(*exec.Cmd) {}

// ShutdownSignals are the signals that stop the JSON-RPC server.
func ShutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// TerminalSignals are the signals that stop the terminal UI.
func TerminalSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
