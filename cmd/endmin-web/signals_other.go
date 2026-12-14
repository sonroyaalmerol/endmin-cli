//go:build !unix && !windows

package main

import "os"

// serverSignals are the signals that stop the web server.
func serverSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// bridgeSignals stop the bridge subcommand.
func bridgeSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
