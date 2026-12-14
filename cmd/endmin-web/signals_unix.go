//go:build unix

package main

import (
	"os"
	"syscall"
)

// serverSignals are the signals that stop the web server.
func serverSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

// bridgeSignals stop the bridge subcommand.
func bridgeSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
