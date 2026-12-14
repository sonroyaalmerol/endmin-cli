//go:build unix

package main

import (
	"os"
	"syscall"
)

// serveSignals are the signals that stop the JSON-RPC server.
func serveSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

// tuiSignals are the signals that stop the terminal UI. SIGINT belongs to the
// UI itself (Ctrl-C is an in-app cancel), so the UI stops on SIGTERM/SIGHUP.
func tuiSignals() []os.Signal {
	return []os.Signal{syscall.SIGTERM, syscall.SIGHUP}
}

// bridgeSignals stop the bridge subcommand.
func bridgeSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
