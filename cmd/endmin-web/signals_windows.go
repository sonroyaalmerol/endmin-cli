//go:build windows

package main

import "os"

// serverSignals are the signals that stop the web server. Windows only delivers
// os.Interrupt (Ctrl-C / Ctrl-Break); there is no SIGTERM.
func serverSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// bridgeSignals stop the bridge subcommand.
func bridgeSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
