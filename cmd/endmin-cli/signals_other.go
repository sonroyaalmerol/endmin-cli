//go:build !unix && !windows

package main

import "os"

// serveSignals are the signals that stop the JSON-RPC server.
func serveSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// tuiSignals are the signals that stop the terminal UI.
func tuiSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// bridgeSignals stop the bridge subcommand.
func bridgeSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
